package gsheets

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace/workspacetest"
)

type sent struct {
	method, rng, query, rawPath string
	body                        map[string]any
}

func setup(t *testing.T) (*workspacetest.Fake, *Adapter, *[]sent) {
	f := workspacetest.New(t)
	f.Files["S1"] = map[string]any{"id": "S1", "name": "Budget", "mimeType": mimeType}
	f.Files["S2"] = map[string]any{"id": "S2", "name": "Other", "mimeType": mimeType}
	f.Files["DOC"] = map[string]any{"id": "DOC", "name": "Plan", "mimeType": "application/vnd.google-apps.document"}
	var calls []sent
	f.Handle("GET /v4/spreadsheets/S1", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"spreadsheetId":"S1","spreadsheetUrl":"https://docs.google.com/spreadsheets/d/S1/edit",
			"properties":{"title":"Budget"},"sheets":[{"properties":{"sheetId":0,"title":"2026","gridProperties":{"rowCount":1000,"columnCount":26}}},
			{"properties":{"sheetId":7,"title":"Old tab","gridProperties":{"rowCount":10,"columnCount":5}}}]}`))
	})
	f.Handle("POST /v4/spreadsheets/{rest}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strings.CutSuffix(r.PathValue("rest"), ":batchUpdate")
		if f.Files[id] == nil {
			workspacetest.Error(w, http.StatusNotFound, "Requested entity was not found.")
			return
		}
		in := workspacetest.JSON(r)
		calls = append(calls, sent{r.Method, ":batchUpdate", r.URL.RawQuery, r.URL.EscapedPath(), in})
		var replies []any
		for _, req := range in["requests"].([]any) {
			if add, ok := req.(map[string]any)["addSheet"]; ok {
				replies = append(replies, map[string]any{"addSheet": add})
			} else {
				replies = append(replies, map[string]any{})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"replies": replies})
	})
	f.Handle("/v4/spreadsheets/{id}/values/{rest}", func(w http.ResponseWriter, r *http.Request) {
		if f.Files[r.PathValue("id")] == nil {
			workspacetest.Error(w, http.StatusNotFound, "Requested entity was not found.")
			return
		}
		rng := r.PathValue("rest")
		calls = append(calls, sent{r.Method, rng, r.URL.RawQuery, r.URL.EscapedPath(), workspacetest.JSON(r)})
		switch {
		case r.Method == http.MethodGet && rng == "Big":
			rows := make([][]int, 3000)
			for i := range rows {
				rows[i] = []int{i, i}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"range": "Big!A1:B3000", "values": rows})
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"range":"2026!A1:B2","values":[["Item","Cost"],["Coffee","4.50"]]}`))
		case strings.HasSuffix(rng, ":clear"):
			_, _ = w.Write([]byte(`{"clearedRange":"2026!A2:D20"}`))
		case strings.HasSuffix(rng, ":append"):
			_, _ = w.Write([]byte(`{"updates":{"updatedRange":"2026!A3:B3","updatedRows":1,"updatedCells":2}}`))
		default:
			_, _ = w.Write([]byte(`{"updatedRange":"2026!A1:B1","updatedRows":1,"updatedCells":2}`))
		}
	})
	return f, New(f.Options()), &calls
}

func call(t *testing.T, a *Adapter, conn connectors.Connection, target, tool, args string) (string, error) {
	t.Helper()
	out, err := a.Call(context.Background(), conn, target, tool, json.RawMessage(args))
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

func TestCheckAndTarget(t *testing.T) {
	f, a, _ := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	ctx := context.Background()
	if err := a.Check(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.Scope, "auth/spreadsheets") {
		t.Errorf("scope = %q", f.Scope)
	}
	if got, err := a.Target(ctx, conn, "https://docs.google.com/spreadsheets/d/S1/edit#gid=0"); err != nil || got != "S1" {
		t.Errorf("Target = %q, %v", got, err)
	}
	if _, err := a.Target(ctx, conn, "DOC"); err == nil {
		t.Error("a document passed as a spreadsheet")
	}
}

func TestReads(t *testing.T) {
	f, a, calls := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	out, err := call(t, a, conn, "S1", "get", `{}`)
	if err != nil || !strings.Contains(out, `"tabs":[{"title":"2026","rows":1000,"columns":26},{"title":"Old tab","rows":10,"columns":5}]`) {
		t.Errorf("get = %s, %v", out, err)
	}
	out, err = call(t, a, conn, "S1", "read_range", `{"range":"2026!A1:B2"}`)
	if err != nil || out != `{"range":"2026!A1:B2","rows":[["Item","Cost"],["Coffee","4.50"]]}` {
		t.Errorf("read_range = %s, %v", out, err)
	}
	if c := (*calls)[0]; c.rng != "2026!A1:B2" || !strings.HasSuffix(c.rawPath, "2026%21A1%3AB2") && !strings.HasSuffix(c.rawPath, "2026!A1%3AB2") {
		t.Errorf("read sent %+v", c)
	}
	out, err = call(t, a, conn, "S1", "read_range", `{"range":"Big"}`)
	if err != nil || !strings.Contains(out, "only the first 2500 of 3000 rows") {
		t.Errorf("big read = %.200s, %v", out, err)
	}
	out, err = call(t, a, conn, "*", "find", `{"name":"Bud"}`)
	if err != nil || !strings.Contains(out, "Budget") || strings.Contains(out, "Plan") {
		t.Errorf("find = %s, %v", out, err)
	}
}

func TestWrites(t *testing.T) {
	f, a, calls := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	out, err := call(t, a, conn, "S1", "write_range", `{"range":"2026!A1","rows":[["Total","=SUM(B2:B9)"]]}`)
	if err != nil || out != `{"updated_range":"2026!A1:B1","updated_rows":1,"updated_cells":2}` {
		t.Errorf("write_range = %s, %v", out, err)
	}
	if c := (*calls)[0]; c.method != http.MethodPut || !strings.Contains(c.query, "valueInputOption=USER_ENTERED") || c.body["majorDimension"] != "ROWS" {
		t.Errorf("write sent %+v", c)
	}
	out, err = call(t, a, conn, "S1", "append_rows", `{"range":"2026","rows":[["Tea",3]]}`)
	if err != nil || !strings.Contains(out, `"updated_range":"2026!A3:B3"`) {
		t.Errorf("append_rows = %s, %v", out, err)
	}
	if c := (*calls)[1]; c.method != http.MethodPost || c.rng != "2026:append" || !strings.Contains(c.query, "insertDataOption=INSERT_ROWS") {
		t.Errorf("append sent %+v", c)
	}
	out, err = call(t, a, conn, "*", "create", `{"title":"Q4","folder_id":"F","rows":[["a"]]}`)
	if err != nil || !strings.Contains(out, `"id":"NEW"`) || f.Created[0]["mimeType"] != mimeType {
		t.Errorf("create = %s, %v", out, err)
	}
	if c := (*calls)[2]; c.rng != "A1" || c.method != http.MethodPut {
		t.Errorf("create's rows sent %+v", c)
	}
	big := fmt.Sprintf(`{"range":"A1","rows":[%s["x"]]}`, strings.Repeat(`["x"],`, maxCells))
	if _, err := call(t, a, conn, "S1", "write_range", big); err == nil {
		t.Error("too many cells written")
	}
}

func TestTargetEnforced(t *testing.T) {
	f, a, calls := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	for tool, args := range map[string]string{
		"get":          `{"spreadsheet_id":"S2"}`,
		"read_range":   `{"spreadsheet_id":"S2","range":"A1"}`,
		"write_range":  `{"spreadsheet_id":"S2","range":"A1","rows":[["x"]]}`,
		"append_rows":  `{"spreadsheet_id":"S2","range":"A1","rows":[["x"]]}`,
		"create":       `{"title":"x","folder_id":"F"}`,
		"clear_range":  `{"spreadsheet_id":"S2","range":"A1"}`,
		"format_range": `{"spreadsheet_id":"S2","range":"A1","bold":true}`,
		"add_tab":      `{"spreadsheet_id":"S2","title":"x"}`,
		"update_tab":   `{"spreadsheet_id":"S2","tab":"x","new_title":"y"}`,
		"delete_tab":   `{"spreadsheet_id":"S2","tab":"x"}`,
	} {
		if _, err := call(t, a, conn, "S1", tool, args); err == nil || !strings.Contains(err.Error(), "only the spreadsheet S1") {
			t.Errorf("%s outside the target: %v", tool, err)
		}
	}
	if len(*calls) > 0 || len(f.Created) > 0 {
		t.Error("a call outside the target reached Google")
	}
	if _, err := call(t, a, conn, "S1", "read_range", `{"spreadsheet_id":"../S1","range":"A1"}`); err == nil {
		t.Error("a bad id passed")
	}
}

func TestAPIError(t *testing.T) {
	f, a, _ := setup(t)
	_, err := call(t, a, f.Conn(connectors.GoogleSheets, ""), "*", "read_range", `{"spreadsheet_id":"GONE","range":"A1"}`)
	if err == nil || !strings.Contains(err.Error(), "reading the range: Google answered 404 Not Found") {
		t.Errorf("err = %v", err)
	}
}

// requestOf is the one request a batchUpdate sent.
func requestOf(t *testing.T, c sent, kind string) map[string]any {
	t.Helper()
	reqs := c.body["requests"].([]any)
	if c.rng != ":batchUpdate" || len(reqs) != 1 {
		t.Fatalf("sent %+v", c)
	}
	r, ok := reqs[0].(map[string]any)[kind].(map[string]any)
	if !ok {
		t.Fatalf("sent %v, not %s", reqs[0], kind)
	}
	return r
}

func TestTabs(t *testing.T) {
	f, a, calls := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	out, err := call(t, a, conn, "S1", "add_tab", `{"title":" It's new ","rows":[["a","b"]]}`)
	if err != nil || !strings.Contains(out, `"tab":"It's new"`) {
		t.Errorf("add_tab = %s, %v", out, err)
	}
	if r := requestOf(t, (*calls)[0], "addSheet"); r["properties"].(map[string]any)["title"] != "It's new" {
		t.Errorf("add_tab sent %v", r)
	}
	if c := (*calls)[1]; c.method != http.MethodPut || c.rng != "'It''s new'!A1" {
		t.Errorf("add_tab's rows sent %+v", c)
	}

	out, err = call(t, a, conn, "S1", "update_tab", `{"tab":"old TAB","new_title":"Archive","frozen_rows":1}`)
	if err != nil || !strings.Contains(out, `"tab":"Old tab"`) {
		t.Errorf("update_tab = %s, %v", out, err)
	}
	r := requestOf(t, (*calls)[2], "updateSheetProperties")
	props := r["properties"].(map[string]any)
	if r["fields"] != "title,gridProperties.frozenRowCount" || props["sheetId"] != 7.0 || props["title"] != "Archive" ||
		props["gridProperties"].(map[string]any)["frozenRowCount"] != 1.0 {
		t.Errorf("update_tab sent %v", r)
	}
	if _, err := call(t, a, conn, "S1", "update_tab", `{"tab":"2026"}`); err == nil {
		t.Error("update_tab without a change passed")
	}

	if _, err := call(t, a, conn, "S1", "delete_tab", `{"tab":"Old tab"}`); err != nil {
		t.Fatal(err)
	}
	if r := requestOf(t, (*calls)[3], "deleteSheet"); r["sheetId"] != 7.0 {
		t.Errorf("delete_tab sent %v", r)
	}
	if _, err := call(t, a, conn, "S1", "delete_tab", `{"tab":"Nope"}`); err == nil || !strings.Contains(err.Error(), `no tab "Nope"`) {
		t.Errorf("missing tab: %v", err)
	}
	if len(*calls) != 4 {
		t.Errorf("%d calls, want 4", len(*calls))
	}
}

func TestClearAndFormat(t *testing.T) {
	f, a, calls := setup(t)
	conn := f.Conn(connectors.GoogleSheets, "")
	out, err := call(t, a, conn, "S1", "clear_range", `{"range":"2026!A2:D20"}`)
	if err != nil || out != `{"cleared_range":"2026!A2:D20"}` {
		t.Errorf("clear_range = %s, %v", out, err)
	}
	if c := (*calls)[0]; c.method != http.MethodPost || c.rng != "2026!A2:D20:clear" {
		t.Errorf("clear sent %+v", c)
	}

	_, err = call(t, a, conn, "S1", "format_range", `{"range":"'Old tab'!A1:B1","bold":true,"background_color":"#FF8000",
		"number_format":"currency","number_pattern":"#,##0.00","align":"center","wrap":false}`)
	if err != nil {
		t.Fatal(err)
	}
	r := requestOf(t, (*calls)[1], "repeatCell")
	got, _ := json.Marshal(r)
	want := `{"cell":{"userEnteredFormat":{"backgroundColor":{"blue":0,"green":0.5019607843137255,"red":1},` +
		`"horizontalAlignment":"CENTER","numberFormat":{"pattern":"#,##0.00","type":"CURRENCY"},"textFormat":{"bold":true},"wrapStrategy":"OVERFLOW_CELL"}},` +
		`"fields":"userEnteredFormat.textFormat.bold,userEnteredFormat.backgroundColor,userEnteredFormat.numberFormat,` +
		`userEnteredFormat.horizontalAlignment,userEnteredFormat.wrapStrategy",` +
		`"range":{"endColumnIndex":2,"endRowIndex":1,"sheetId":7,"startColumnIndex":0,"startRowIndex":0}}`
	if string(got) != want {
		t.Errorf("format sent\n%s\nwant\n%s", got, want)
	}
	for args, msg := range map[string]string{
		`{"range":"A1"}`:                         "at least one format",
		`{"range":"A1","text_color":"red"}`:      "#RRGGBB",
		`{"range":"A1","align":"justify"}`:       "left, center or right",
		`{"range":"A1","number_format":"MONEY"}`: "number_format is one of",
		`{"range":"Nope!A1","bold":true}`:        `no tab "Nope"`,
		`{"range":"2026!A1:5","bold":true}`:      "not a range",
	} {
		if _, err := call(t, a, conn, "S1", "format_range", args); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%s: %v, want %q", args, err, msg)
		}
	}
}

func TestGridRange(t *testing.T) {
	var sh sheet
	if err := json.Unmarshal([]byte(`{"sheets":[{"properties":{"sheetId":0,"title":"2026"}},
		{"properties":{"sheetId":7,"title":"It's"}},{"properties":{"sheetId":9,"title":"A1"}}]}`), &sh); err != nil {
		t.Fatal(err)
	}
	for rng, want := range map[string]string{
		"2026":            `{"sheetId":0}`,
		"'It''s'":         `{"sheetId":7}`,
		"A1":              `{"sheetId":9}`,
		"B2":              `{"endColumnIndex":2,"endRowIndex":2,"sheetId":0,"startColumnIndex":1,"startRowIndex":1}`,
		"'It''s'!AA10:AB": `{"endColumnIndex":28,"sheetId":7,"startColumnIndex":26,"startRowIndex":9}`,
		"2026!B:C":        `{"endColumnIndex":3,"sheetId":0,"startColumnIndex":1}`,
		"2026!2:5":        `{"endRowIndex":5,"sheetId":0,"startRowIndex":1}`,
		"2026!A:5":        "",
		"2026!B":          "",
		"2026!A0":         "",
		"'open":           "",
		"'It''s'A1":       "",
	} {
		g, err := sh.gridRange(rng)
		got, _ := json.Marshal(g)
		if want == "" && err == nil || want != "" && string(got) != want {
			t.Errorf("%s = %s, %v; want %s", rng, got, err, want)
		}
	}
}
