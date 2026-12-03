package hubspot

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// moreTools find what a record's fields may hold, link records, and read
// what happened with a customer.
func (a *Adapter) moreTools() apitool.Set {
	return apitool.Set{
		{
			Name: "list_pipelines",
			Description: "List the pipelines of deals or tickets, with their stages. A deal's dealstage and pipeline, " +
				"and a ticket's hs_pipeline_stage and hs_pipeline, are set by these ids, not the names people see.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {
				"object_type": {"type": "string", "enum": ["deals", "tickets"]}
			}, "required": ["object_type"]}`),
			Run: apitool.Typed(a.listPipelines),
		},
		{
			Name: "list_properties",
			Description: "List the properties records of a type have, with their names, kinds, and the values a choice " +
				"may take, such as a lead status's. Use it to find a field's name, or what to set it to.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {` + objectType + `,
				"query": {"type": "string", "description": "Only properties whose name or label holds this."}
			}, "required": ["object_type"]}`),
			Run: apitool.Typed(a.listProperties),
		},
		{
			Name:        "associate",
			Description: "Link two records, such as a deal to its contact or company, as HubSpot links them by default.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {
				"from_type": {"type": "string", "enum": ["contacts", "companies", "deals", "tickets"]},
				"from_id": {"type": "string"},
				"to_type": {"type": "string", "enum": ["contacts", "companies", "deals", "tickets"]},
				"to_id": {"type": "string"}
			}, "required": ["from_type", "from_id", "to_type", "to_id"]}`),
			Write: true,
			Run:   apitool.Typed(a.associate),
		},
		{
			Name:        "list_activity",
			Description: "Read what happened with a record, newest first: its notes, emails, calls and meetings.",
			Parameters: apitool.Schema(`{"type": "object", "properties": {` + objectType + `,
				"id": {"type": "string"},
				"limit": {"type": "integer", "minimum": 1, "maximum": 50, "description": "How many, 20 by default."}
			}, "required": ["object_type", "id"]}`),
			Run: apitool.Typed(a.listActivity),
		},
	}
}

// Pipeline is a pipeline with its stages, in their order.
type Pipeline struct {
	ID     string  `json:"id"`
	Label  string  `json:"label"`
	Stages []Stage `json:"stages"`
}

type Stage struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type stageJSON struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	DisplayOrder int    `json:"displayOrder"`
}

type pipelineJSON struct {
	stageJSON
	Stages []stageJSON `json:"stages"`
}

func byOrder[T interface{ order() int }](x, y T) int { return x.order() - y.order() }

func (s stageJSON) order() int    { return s.DisplayOrder }
func (p pipelineJSON) order() int { return p.DisplayOrder }

func (a *Adapter) listPipelines(ctx context.Context, conn connectors.Connection, _ string, in struct {
	ObjectType string `json:"object_type"`
},
) (any, error) {
	if in.ObjectType != "deals" && in.ObjectType != "tickets" {
		return nil, fmt.Errorf("%q has no pipelines; deals and tickets do", web.Short(in.ObjectType, 40))
	}
	var r struct {
		Results []pipelineJSON `json:"results"`
	}
	if err := a.call(ctx, conn, http.MethodGet, "/crm/v3/pipelines/"+in.ObjectType, nil, &r); err != nil {
		return nil, err
	}
	slices.SortStableFunc(r.Results, byOrder[pipelineJSON])
	out := []Pipeline{}
	for _, p := range r.Results {
		slices.SortStableFunc(p.Stages, byOrder[stageJSON])
		v := Pipeline{ID: p.ID, Label: p.Label, Stages: []Stage{}}
		for _, s := range p.Stages {
			v.Stages = append(v.Stages, Stage{ID: s.ID, Label: s.Label})
		}
		out = append(out, v)
	}
	return out, nil
}

// Property is a field records of a type have. Options are a choice's
// values, as label=value.
type Property struct {
	Name    string   `json:"name"`
	Label   string   `json:"label"`
	Type    string   `json:"type"`
	Options []string `json:"options,omitempty"`
}

// maxProperties bounds list_properties, as a portal can have hundreds.
const maxProperties = 150

func (a *Adapter) listProperties(ctx context.Context, conn connectors.Connection, _ string, in struct {
	ObjectType string `json:"object_type"`
	Query      string `json:"query"`
},
) (any, error) {
	t, err := typeOf(in.ObjectType)
	if err != nil {
		return nil, err
	}
	var r struct {
		Results []struct {
			Name      string `json:"name"`
			Label     string `json:"label"`
			Type      string `json:"type"`
			Hidden    bool   `json:"hidden"`
			Calculate bool   `json:"calculated"`
			Options   []struct {
				Label  string `json:"label"`
				Value  string `json:"value"`
				Hidden bool   `json:"hidden"`
			} `json:"options"`
		} `json:"results"`
	}
	if err := a.call(ctx, conn, http.MethodGet, "/crm/v3/properties/"+t, nil, &r); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(in.Query))
	out := []Property{}
	more := false
	for _, p := range r.Results {
		if p.Hidden || q != "" && !strings.Contains(strings.ToLower(p.Name+" "+p.Label), q) {
			continue
		}
		if len(out) == maxProperties {
			more = true
			break
		}
		v := Property{Name: p.Name, Label: p.Label, Type: p.Type}
		for _, o := range p.Options {
			if !o.Hidden {
				v.Options = append(v.Options, o.Label+"="+o.Value)
			}
		}
		out = append(out, v)
	}
	return map[string]any{"properties": out, "more": more}, nil
}

func (a *Adapter) associate(ctx context.Context, conn connectors.Connection, _ string, in struct {
	FromType string `json:"from_type"`
	FromID   string `json:"from_id"`
	ToType   string `json:"to_type"`
	ToID     string `json:"to_id"`
},
) (any, error) {
	from, err := typeOf(in.FromType)
	if err != nil {
		return nil, err
	}
	to, err := typeOf(in.ToType)
	if err != nil {
		return nil, err
	}
	fromID, err := idOf(in.FromID)
	if err != nil {
		return nil, err
	}
	toID, err := idOf(in.ToID)
	if err != nil {
		return nil, err
	}
	path := "/crm/v4/objects/" + from + "/" + fromID + "/associations/default/" + to + "/" + toID
	if err := a.call(ctx, conn, http.MethodPut, path, nil, nil); err != nil {
		return nil, err
	}
	return map[string]any{"linked": true, "from": from + "/" + fromID, "to": to + "/" + toID}, nil
}

// activities are the kinds list_activity reads, with the properties that
// hold their time, title and text.
var activities = []struct {
	kind, time, title, body string
}{
	{"notes", "hs_timestamp", "", "hs_note_body"},
	{"emails", "hs_timestamp", "hs_email_subject", "hs_email_text"},
	{"calls", "hs_timestamp", "hs_call_title", "hs_call_body"},
	{"meetings", "hs_meeting_start_time", "hs_meeting_title", "hs_meeting_body"},
}

// Activity is one thing that happened with a record.
type Activity struct {
	Kind  string    `json:"kind"`
	ID    string    `json:"id"`
	At    time.Time `json:"at,omitzero"`
	Title string    `json:"title,omitempty"`
	Text  string    `json:"text,omitempty"`
	// Direction is an email's: INCOMING_EMAIL or EMAIL, sent.
	Direction string `json:"direction,omitempty"`
}

// maxActivityIDs bounds the activities of one kind read for a record.
const maxActivityIDs = 100

func (a *Adapter) listActivity(ctx context.Context, conn connectors.Connection, _ string, in struct {
	ObjectType string `json:"object_type"`
	ID         string `json:"id"`
	Limit      int    `json:"limit"`
},
) (any, error) {
	t, err := typeOf(in.ObjectType)
	if err != nil {
		return nil, err
	}
	id, err := idOf(in.ID)
	if err != nil {
		return nil, err
	}
	out := []Activity{}
	var missing []string
	for _, k := range activities {
		var links struct {
			Results []struct {
				ToObjectID json.Number `json:"toObjectId"`
			} `json:"results"`
		}
		q := url.Values{"limit": {strconv.Itoa(maxActivityIDs)}}
		err := a.call(ctx, conn, http.MethodGet, "/crm/v4/objects/"+t+"/"+id+"/associations/"+k.kind+"?"+q.Encode(), nil, &links)
		// A kind the key may not read is left out, and said.
		if st := web.Status(err); st == http.StatusForbidden || st == http.StatusUnauthorized {
			missing = append(missing, k.kind)
			continue
		}
		if err != nil {
			return nil, err
		}
		if len(links.Results) == 0 {
			continue
		}
		inputs := []map[string]string{}
		for _, l := range links.Results {
			inputs = append(inputs, map[string]string{"id": l.ToObjectID.String()})
		}
		props := []string{k.time, k.body}
		if k.title != "" {
			props = append(props, k.title)
		}
		if k.kind == "emails" {
			props = append(props, "hs_email_direction")
		}
		var r struct {
			Results []struct {
				ID         string            `json:"id"`
				Properties map[string]string `json:"properties"`
			} `json:"results"`
		}
		err = a.call(ctx, conn, http.MethodPost, "/crm/v3/objects/"+k.kind+"/batch/read",
			map[string]any{"inputs": inputs, "properties": props}, &r)
		if st := web.Status(err); st == http.StatusForbidden || st == http.StatusUnauthorized {
			missing = append(missing, k.kind)
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, x := range r.Results {
			v := Activity{
				Kind: strings.TrimSuffix(k.kind, "s"), ID: x.ID, Title: x.Properties[k.title],
				Text:      web.Cut(strings.TrimSpace(htmlText(x.Properties[k.body])), maxValue, "…"),
				Direction: x.Properties["hs_email_direction"],
			}
			v.At, _ = time.Parse(time.RFC3339, x.Properties[k.time])
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(x, y Activity) int { return y.At.Compare(x.At) })
	limit := apitool.Limit(in.Limit, 20, 50)
	res := map[string]any{"activity": out[:min(len(out), limit)], "more": len(out) > limit}
	if len(missing) > 0 {
		res["not_read"] = strings.Join(missing, ", ") + ": the service key lacks the scope to read them"
	}
	return res, nil
}

var (
	lineTags = regexp.MustCompile(`(?i)<br\s*/?>|</(p|div|li|tr|h[1-6])>`)
	anyTag   = regexp.MustCompile(`<[^>]*>`)
)

// htmlText is a note's or a call's HTML as plain text.
func htmlText(s string) string {
	s = lineTags.ReplaceAllString(s, "\n")
	return html.UnescapeString(anyTag.ReplaceAllString(s, ""))
}
