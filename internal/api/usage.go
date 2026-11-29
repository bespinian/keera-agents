package api

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/bespinian/keera-agents/internal/billing"
	"github.com/bespinian/keera-agents/internal/store"
)

// usageGroups are what the usage report can be grouped by.
var usageGroups = []string{"project", "agent", "user", "day"}

// chartLines is how many groups get a line of their own. The panel has five
// colours, and the rest share a grey line.
const chartLines = 5

// usageRow is one group's tasks and machine cost in the window.
type usageRow struct {
	Group string `json:"group"`
	// Name is never empty: a deleted project goes by its id.
	Name string `json:"name"`
	// Note is a second line under the name, such as an owner's email.
	Note string `json:"note,omitempty"`
	// Kind is an agent's or workspace's, so the panel can link to it.
	Kind       string `json:"kind,omitempty"`
	Deleted    bool   `json:"deleted,omitempty"`
	Tasks      int64  `json:"tasks"`
	Failed     int64  `json:"failed"`
	CostMicros int64  `json:"cost_micros"`
}

// usageChart is tasks and machine cost over time, a line for each of the
// busiest groups and one for the rest.
type usageChart struct {
	Bucket string      `json:"bucket"`
	At     []time.Time `json:"at"`
	Lines  []usageLine `json:"lines"`
	// CostLines rank the groups by cost, which can pick other groups than
	// tasks do: a workspace runs no tasks, but costs.
	CostLines []usageLine `json:"cost_lines"`
}

// usageLine is one group's tasks, or its cost in micro-CHF on a cost line,
// a value for each time in At.
type usageLine struct {
	Group  string  `json:"group"`
	Other  bool    `json:"other,omitempty"`
	Total  int64   `json:"total"`
	Counts []int64 `json:"counts"`
}

// usage is the organisation's tasks and machine cost over a window, grouped
// by project, agent, user or day. An agent's or workspace's use counts under
// its project and owner as they are now. Administrators only, as Billing.
func (s *Server) usage(w http.ResponseWriter, r *http.Request, p Principal) error {
	if !p.CanAdmin() {
		return forbid("only an administrator can read the organisation's usage")
	}
	groupBy := cmp.Or(r.URL.Query().Get("group_by"), "project")
	if !slices.Contains(usageGroups, groupBy) {
		return badRequest("group_by is project, agent, user or day")
	}
	window, err := parseWindow(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	daily := isDaily(window)
	zone, _ := time.LoadLocation(defaultZone)
	at := store.Buckets(time.Now().Add(-window), time.Now(), daily, zone)
	points, err := s.st.Usage(ctx, p.OrgID, at[0], daily, zone)
	if err != nil {
		return err
	}

	var projects map[string]string
	if groupBy == "project" {
		cat, err := s.gw.Catalog(ctx, p.OrgID, "")
		if err != nil {
			return gatewayErr(err)
		}
		projects = make(map[string]string, len(cat.Projects))
		for _, pr := range cat.Projects {
			projects[pr.ID] = pr.Name
		}
	}
	b := s.opts.Billing
	var prices billing.Prices
	if b.On() {
		prices = b.Prices()
	}
	rows, chart := usageReport(points, at, groupBy, zone, prices, projects)
	chart.Bucket = store.BucketUnit(daily)
	return writeJSON(w, http.StatusOK, map[string]any{
		"group_by": groupBy, "billing": b.On(), "data": rows, "chart": chart,
	})
}

// usageReport sums the points per group, for the table, and per group and
// time, for the chart. Each point is costed on its own, so the table and the
// chart add up to the same.
func usageReport(points []store.UsagePoint, at []time.Time, groupBy string, zone *time.Location,
	prices billing.Prices, projects map[string]string,
) ([]usageRow, usageChart) {
	index := make(map[int64]int, len(at))
	for i, t := range at {
		index[t.Unix()] = i
	}
	rows := map[string]*usageRow{}
	tasks := map[string][]int64{}
	costs := map[string][]int64{}
	for _, pt := range points {
		i, ok := index[pt.At.Unix()]
		if !ok {
			continue
		}
		named := usageRowOf(pt, groupBy, zone, projects)
		row := rows[named.Group]
		if row == nil {
			row = &named
			rows[named.Group] = row
		}
		cost := prices.Cost(pt.MachineUse)
		row.Tasks += pt.Tasks
		row.Failed += pt.Failed
		row.CostMicros += cost

		// A report by day draws one line, as each day is one point.
		line := row.Group
		if groupBy == "day" {
			line = ""
		}
		if tasks[line] == nil {
			tasks[line], costs[line] = make([]int64, len(at)), make([]int64, len(at))
		}
		tasks[line][i] += pt.Tasks
		costs[line][i] += cost
	}

	out := make([]usageRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b usageRow) int { return cmp.Compare(a.Group, b.Group) })
	return out, usageChart{At: at, Lines: topLines(tasks), CostLines: topLines(costs)}
}

// usageRowOf is the empty row of the group a point belongs to, named.
func usageRowOf(pt store.UsagePoint, groupBy string, zone *time.Location, projects map[string]string) usageRow {
	switch groupBy {
	case "project":
		if pt.ProjectID == "" {
			return usageRow{Name: "No project"}
		}
		name, ok := projects[pt.ProjectID]
		return usageRow{Group: pt.ProjectID, Name: cmp.Or(name, pt.ProjectID), Deleted: !ok}
	case "user":
		row := usageRow{Group: pt.OwnerID, Name: cmp.Or(pt.OwnerName, pt.OwnerEmail)}
		if pt.OwnerName != "" {
			row.Note = pt.OwnerEmail
		}
		return row
	case "day":
		day := pt.At.In(zone).Format(time.DateOnly)
		return usageRow{Group: day, Name: day}
	}
	kind := "Agent"
	if pt.Kind == store.KindWorkspace {
		kind = "Workspace"
	}
	return usageRow{
		Group: pt.AgentID, Name: pt.Name, Note: kind + " · " + pt.OwnerEmail, Kind: pt.Kind, Deleted: pt.Deleted,
	}
}

// topLines keeps a line for each of the chartLines groups with the most, and
// sums the rest into one. Groups with nothing get no line.
func topLines(groups map[string][]int64) []usageLine {
	lines := []usageLine{}
	for g, counts := range groups {
		l := usageLine{Group: g, Counts: counts}
		for _, c := range counts {
			l.Total += c
		}
		if l.Total > 0 {
			lines = append(lines, l)
		}
	}
	slices.SortFunc(lines, func(a, b usageLine) int {
		return cmp.Or(cmp.Compare(b.Total, a.Total), cmp.Compare(a.Group, b.Group))
	})
	if len(lines) <= chartLines {
		return lines
	}
	other := usageLine{Other: true, Counts: make([]int64, len(lines[0].Counts))}
	for _, l := range lines[chartLines:] {
		other.Total += l.Total
		for i, c := range l.Counts {
			other.Counts[i] += c
		}
	}
	return append(lines[:chartLines], other)
}
