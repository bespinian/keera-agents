package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/billing"
	"github.com/bespinian/keera-agents/internal/store"
)

func TestUsageIsForAdministrators(t *testing.T) {
	s := testServer(t)
	for _, tc := range []struct {
		name, query string
		p           Principal
		status      int
	}{
		{"a member", "", member, http.StatusForbidden},
		{"an unknown grouping", "?group_by=model", admin, http.StatusBadRequest},
		{"too long a window", "?since=2200h", admin, http.StatusBadRequest},
	} {
		w := httptest.NewRecorder()
		s.answer(w, s.usage(w, httptest.NewRequest("GET", "/api/v1/usage"+tc.query, nil), tc.p))
		if w.Code != tc.status {
			t.Errorf("%s: %d, want %d", tc.name, w.Code, tc.status)
		}
	}
}

func TestUsageReportGroupsAndCostsEachPoint(t *testing.T) {
	zurich, _ := time.LoadLocation("Europe/Zurich")
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, zurich) }
	at := []time.Time{day(16), day(17)}
	hour := store.MachineUse{CPUMilliSeconds: 1000 * 3600}
	scout := store.UsagePoint{
		AgentID: "agt_1", Name: "Scout", Kind: store.KindAgent, ProjectID: "prj_1",
		OwnerID: "usr_1", OwnerEmail: "ada@acme.ch", OwnerName: "Ada",
	}
	desk := store.UsagePoint{
		AgentID: "agt_2", Name: "Desk", Kind: store.KindWorkspace, ProjectID: "prj_gone",
		OwnerID: "usr_1", OwnerEmail: "ada@acme.ch", OwnerName: "Ada", Deleted: true,
	}
	point := func(p store.UsagePoint, at time.Time, tasks, failed int64, use store.MachineUse) store.UsagePoint {
		p.At, p.Tasks, p.Failed, p.MachineUse = at, tasks, failed, use
		return p
	}
	points := []store.UsagePoint{
		point(scout, day(16), 3, 1, hour),
		point(desk, day(16), 0, 0, hour),
		point(scout, day(17), 2, 0, store.MachineUse{}),
	}
	prices := billing.Prices{CPUHour: 100_000}
	projects := map[string]string{"prj_1": "Sales"}

	rows, chart := usageReport(points, at, "agent", zurich, prices, projects)
	if len(rows) != 2 {
		t.Fatalf("by agent: %+v", rows)
	}
	if r := rows[0]; r.Group != "agt_1" || r.Tasks != 5 || r.Failed != 1 || r.CostMicros != 100_000 ||
		r.Note != "Agent · ada@acme.ch" {
		t.Errorf("Scout: %+v", r)
	}
	if r := rows[1]; !r.Deleted || r.Note != "Workspace · ada@acme.ch" || r.CostMicros != 100_000 {
		t.Errorf("Desk: %+v", r)
	}
	// A workspace runs no tasks, so it has a cost line but no task line.
	if len(chart.Lines) != 1 || fmt.Sprint(chart.Lines[0].Counts) != "[3 2]" || len(chart.CostLines) != 2 {
		t.Errorf("chart: %+v", chart)
	}

	rows, _ = usageReport(points, at, "project", zurich, prices, projects)
	if len(rows) != 2 || rows[0].Name != "Sales" || rows[1].Name != "prj_gone" || !rows[1].Deleted {
		t.Errorf("by project: %+v", rows)
	}
	rows, _ = usageReport(points, at, "user", zurich, prices, projects)
	if len(rows) != 1 || rows[0].Name != "Ada" || rows[0].Note != "ada@acme.ch" || rows[0].CostMicros != 200_000 {
		t.Errorf("by user: %+v", rows)
	}
	rows, chart = usageReport(points, at, "day", zurich, prices, projects)
	if len(rows) != 2 || rows[0].Group != "2026-11-16" || rows[0].Tasks != 3 || rows[0].CostMicros != 200_000 {
		t.Errorf("by day: %+v", rows)
	}
	if len(chart.Lines) != 1 || chart.Lines[0].Group != "" || chart.Lines[0].Total != 5 {
		t.Errorf("by day, one line: %+v", chart.Lines)
	}

	// Without billing, nothing costs.
	rows, chart = usageReport(points, at, "user", zurich, billing.Prices{}, nil)
	if rows[0].CostMicros != 0 || len(chart.CostLines) != 0 {
		t.Errorf("no billing: %+v %+v", rows, chart.CostLines)
	}
}

func TestTopLinesSumTheRest(t *testing.T) {
	groups := map[string][]int64{"empty": {0, 0}}
	for i := range 7 {
		groups[fmt.Sprint("g", i)] = []int64{int64(i), 1}
	}
	lines := topLines(groups)
	if len(lines) != chartLines+1 {
		t.Fatalf("%d lines", len(lines))
	}
	if lines[0].Group != "g6" || lines[0].Total != 7 {
		t.Errorf("first: %+v", lines[0])
	}
	// g0 and g1 are the rest: 0+1 and 1+1.
	if o := lines[chartLines]; !o.Other || o.Total != 3 || fmt.Sprint(o.Counts) != "[1 2]" {
		t.Errorf("other: %+v", o)
	}
	if got := topLines(map[string][]int64{"a": {1}}); len(got) != 1 || got[0].Other {
		t.Errorf("one group: %+v", got)
	}
}
