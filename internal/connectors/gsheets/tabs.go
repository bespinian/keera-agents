package gsheets

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
	"github.com/bespinian/keera-agents/internal/connectors/internal/workspace"
)

type sheet struct {
	SpreadsheetID  string `json:"spreadsheetId"`
	SpreadsheetURL string `json:"spreadsheetUrl"`
	Properties     struct {
		Title string `json:"title"`
	} `json:"properties"`
	Sheets []struct {
		Properties tabProps `json:"properties"`
	} `json:"sheets"`
}

type tabProps struct {
	SheetID        int    `json:"sheetId"`
	Title          string `json:"title"`
	GridProperties struct {
		RowCount    int `json:"rowCount"`
		ColumnCount int `json:"columnCount"`
	} `json:"gridProperties"`
}

func (a *Adapter) spreadsheet(ctx context.Context, s workspace.Settings, id string) (sheet, error) {
	var r sheet
	q := url.Values{"fields": {"spreadsheetId,spreadsheetUrl,properties.title,sheets.properties(sheetId,title,gridProperties)"}}
	err := a.Do(ctx, s, http.MethodGet, a.API+"/"+id+"?"+q.Encode(), nil, &r)
	return r, err
}

// tab finds a tab by its name, in any case if no name matches exactly.
func (r sheet) tab(name string) (tabProps, error) {
	name = strings.TrimSpace(name)
	for _, sh := range r.Sheets {
		if sh.Properties.Title == name {
			return sh.Properties, nil
		}
	}
	for _, sh := range r.Sheets {
		if strings.EqualFold(sh.Properties.Title, name) {
			return sh.Properties, nil
		}
	}
	return tabProps{}, fmt.Errorf("there is no tab %q; get the spreadsheet for its tabs", web.Short(name, 80))
}

// batch changes a spreadsheet with requests, in one go.
func (a *Adapter) batch(ctx context.Context, s workspace.Settings, id string, out any, requests ...any) error {
	return a.Do(ctx, s, http.MethodPost, a.API+"/"+id+":batchUpdate", map[string]any{"requests": requests}, out)
}

// quoteTab is a tab's name as A1 notation writes it.
func quoteTab(name string) string {
	return "'" + strings.ReplaceAll(name, "'", "''") + "'"
}

func (a *Adapter) addTab(ctx context.Context, conn connectors.Connection, target string, in struct {
	SpreadsheetID string  `json:"spreadsheet_id"`
	Title         string  `json:"title"`
	Rows          [][]any `json:"rows"`
},
) (any, error) {
	if err := apitool.Need("title", in.Title); err != nil {
		return nil, err
	}
	if len(in.Rows) > 0 {
		if err := checkRows(in.Rows); err != nil {
			return nil, err
		}
	}
	s, id, err := a.Open(conn, target, in.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	title := strings.TrimSpace(in.Title)
	var r struct {
		Replies []struct {
			AddSheet struct {
				Properties tabProps `json:"properties"`
			} `json:"addSheet"`
		} `json:"replies"`
	}
	if err := a.batch(ctx, s, id, &r, map[string]any{"addSheet": map[string]any{"properties": map[string]any{"title": title}}}); err != nil {
		return nil, fmt.Errorf("adding the tab: %w", err)
	}
	out := map[string]any{"id": id, "tab": title}
	if len(r.Replies) > 0 {
		out["tab"] = r.Replies[0].AddSheet.Properties.Title
	}
	if len(in.Rows) > 0 {
		u, err := a.write(ctx, s, id, quoteTab(out["tab"].(string))+"!A1", in.Rows)
		if err != nil {
			return nil, fmt.Errorf("added the tab, but writing its rows failed: %w", err)
		}
		out["updated_range"] = u.UpdatedRange
	}
	return out, nil
}

func (a *Adapter) updateTab(ctx context.Context, conn connectors.Connection, target string, in struct {
	SpreadsheetID string `json:"spreadsheet_id"`
	Tab           string `json:"tab"`
	NewTitle      string `json:"new_title"`
	FrozenRows    *int   `json:"frozen_rows"`
	FrozenColumns *int   `json:"frozen_columns"`
},
) (any, error) {
	if err := apitool.Need("tab", in.Tab); err != nil {
		return nil, err
	}
	props, fields := map[string]any{}, []string{}
	if t := strings.TrimSpace(in.NewTitle); t != "" {
		props["title"] = t
		fields = append(fields, "title")
	}
	grid := map[string]any{}
	for _, f := range []struct {
		name string
		n    *int
	}{{"frozenRowCount", in.FrozenRows}, {"frozenColumnCount", in.FrozenColumns}} {
		if f.n == nil {
			continue
		}
		if *f.n < 0 {
			return nil, errors.New("freeze 0 or more rows and columns")
		}
		grid[f.name] = *f.n
		fields = append(fields, "gridProperties."+f.name)
	}
	if len(fields) == 0 {
		return nil, errors.New("give new_title, frozen_rows or frozen_columns")
	}
	if len(grid) > 0 {
		props["gridProperties"] = grid
	}
	s, id, err := a.Open(conn, target, in.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	sh, err := a.spreadsheet(ctx, s, id)
	if err != nil {
		return nil, fmt.Errorf("reading the spreadsheet: %w", err)
	}
	tab, err := sh.tab(in.Tab)
	if err != nil {
		return nil, err
	}
	props["sheetId"] = tab.SheetID
	err = a.batch(ctx, s, id, nil, map[string]any{"updateSheetProperties": map[string]any{
		"properties": props, "fields": strings.Join(fields, ","),
	}})
	if err != nil {
		return nil, fmt.Errorf("changing the tab: %w", err)
	}
	return map[string]any{"id": id, "tab": tab.Title, "updated": true}, nil
}

func (a *Adapter) deleteTab(ctx context.Context, conn connectors.Connection, target string, in struct {
	SpreadsheetID string `json:"spreadsheet_id"`
	Tab           string `json:"tab"`
},
) (any, error) {
	if err := apitool.Need("tab", in.Tab); err != nil {
		return nil, err
	}
	s, id, err := a.Open(conn, target, in.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	sh, err := a.spreadsheet(ctx, s, id)
	if err != nil {
		return nil, fmt.Errorf("reading the spreadsheet: %w", err)
	}
	tab, err := sh.tab(in.Tab)
	if err != nil {
		return nil, err
	}
	if len(sh.Sheets) == 1 {
		return nil, fmt.Errorf("%q is the only tab, and a spreadsheet needs one", tab.Title)
	}
	if err := a.batch(ctx, s, id, nil, map[string]any{"deleteSheet": map[string]any{"sheetId": tab.SheetID}}); err != nil {
		return nil, fmt.Errorf("deleting the tab: %w", err)
	}
	return map[string]any{"id": id, "deleted": tab.Title}, nil
}

func (a *Adapter) clearRange(ctx context.Context, conn connectors.Connection, target string, in rangeArgs) (any, error) {
	s, id, err := a.Open(conn, target, in.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	if err := apitool.Need("range", in.Range); err != nil {
		return nil, err
	}
	var r struct {
		ClearedRange string `json:"clearedRange"`
	}
	if err := a.Do(ctx, s, http.MethodPost, a.valuesURL(id, in.Range, ":clear", url.Values{}), map[string]any{}, &r); err != nil {
		return nil, fmt.Errorf("clearing the range: %w", err)
	}
	return map[string]any{"cleared_range": r.ClearedRange}, nil
}

type formatArgs struct {
	SpreadsheetID   string `json:"spreadsheet_id"`
	Range           string `json:"range"`
	Bold            *bool  `json:"bold"`
	Italic          *bool  `json:"italic"`
	TextColor       string `json:"text_color"`
	BackgroundColor string `json:"background_color"`
	NumberFormat    string `json:"number_format"`
	NumberPattern   string `json:"number_pattern"`
	Align           string `json:"align"`
	Wrap            *bool  `json:"wrap"`
}

var numberFormats = []string{"TEXT", "NUMBER", "PERCENT", "CURRENCY", "DATE", "TIME", "DATE_TIME", "SCIENTIFIC"}

// cellFormat is the format the arguments ask for, and the fields it sets.
func (in formatArgs) cellFormat() (map[string]any, []string, error) {
	f, text, fields := map[string]any{}, map[string]any{}, []string{}
	set := func(field string) { fields = append(fields, "userEnteredFormat."+field) }
	if in.Bold != nil {
		text["bold"] = *in.Bold
		set("textFormat.bold")
	}
	if in.Italic != nil {
		text["italic"] = *in.Italic
		set("textFormat.italic")
	}
	if in.TextColor != "" {
		c, err := color(in.TextColor)
		if err != nil {
			return nil, nil, err
		}
		text["foregroundColor"] = c
		set("textFormat.foregroundColor")
	}
	if len(text) > 0 {
		f["textFormat"] = text
	}
	if in.BackgroundColor != "" {
		c, err := color(in.BackgroundColor)
		if err != nil {
			return nil, nil, err
		}
		f["backgroundColor"] = c
		set("backgroundColor")
	}
	if in.NumberFormat != "" || in.NumberPattern != "" {
		t := strings.ToUpper(strings.TrimSpace(in.NumberFormat))
		if t == "" {
			t = "NUMBER"
		}
		if !slices.Contains(numberFormats, t) {
			return nil, nil, fmt.Errorf("number_format is one of %s", strings.Join(numberFormats, ", "))
		}
		n := map[string]any{"type": t}
		if in.NumberPattern != "" {
			n["pattern"] = in.NumberPattern
		}
		f["numberFormat"] = n
		set("numberFormat")
	}
	if in.Align != "" {
		al := strings.ToUpper(strings.TrimSpace(in.Align))
		if al != "LEFT" && al != "CENTER" && al != "RIGHT" {
			return nil, nil, errors.New("align is left, center or right")
		}
		f["horizontalAlignment"] = al
		set("horizontalAlignment")
	}
	if in.Wrap != nil {
		f["wrapStrategy"] = map[bool]string{true: "WRAP", false: "OVERFLOW_CELL"}[*in.Wrap]
		set("wrapStrategy")
	}
	if len(fields) == 0 {
		return nil, nil, errors.New("give at least one format to set, such as bold or background_color")
	}
	return f, fields, nil
}

var hexColor = regexp.MustCompile(`^#?([0-9A-Fa-f]{6})$`)

// color reads #RRGGBB as the API's red, green and blue, from 0 to 1.
func color(s string) (map[string]any, error) {
	m := hexColor.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return nil, fmt.Errorf("%q is not a colour; write it as #RRGGBB", web.Short(s, 40))
	}
	n, _ := strconv.ParseUint(m[1], 16, 32)
	return map[string]any{
		"red":   float64(n>>16&0xff) / 255,
		"green": float64(n>>8&0xff) / 255,
		"blue":  float64(n&0xff) / 255,
	}, nil
}

func (a *Adapter) formatRange(ctx context.Context, conn connectors.Connection, target string, in formatArgs) (any, error) {
	if err := apitool.Need("range", in.Range); err != nil {
		return nil, err
	}
	format, fields, err := in.cellFormat()
	if err != nil {
		return nil, err
	}
	s, id, err := a.Open(conn, target, in.SpreadsheetID)
	if err != nil {
		return nil, err
	}
	sh, err := a.spreadsheet(ctx, s, id)
	if err != nil {
		return nil, fmt.Errorf("reading the spreadsheet: %w", err)
	}
	grid, err := sh.gridRange(in.Range)
	if err != nil {
		return nil, err
	}
	err = a.batch(ctx, s, id, nil, map[string]any{"repeatCell": map[string]any{
		"range": grid, "cell": map[string]any{"userEnteredFormat": format}, "fields": strings.Join(fields, ","),
	}})
	if err != nil {
		return nil, fmt.Errorf("formatting the range: %w", err)
	}
	return map[string]any{"id": id, "range": in.Range, "formatted": true}, nil
}

var cellRef = regexp.MustCompile(`^([A-Za-z]{0,3})([0-9]{0,7})$`)

// gridRange reads a range in A1 notation as the API's grid range: a tab's
// name, cells such as A1:C3, A:C or 2:5 on the first tab, or both, as in
// 'My tab'!A1:C3.
func (r sheet) gridRange(rng string) (map[string]any, error) {
	if len(r.Sheets) == 0 {
		return nil, errors.New("the spreadsheet has no tabs")
	}
	rng = strings.TrimSpace(rng)
	bad := fmt.Errorf("%q is not a range in A1 notation, such as Sheet1!A1:C3", web.Short(rng, 80))
	name, cells := "", rng
	switch {
	case strings.HasPrefix(rng, "'"):
		end := -1
		for i := 1; i < len(rng); i++ {
			if rng[i] != '\'' {
				continue
			}
			if i+1 < len(rng) && rng[i+1] == '\'' {
				i++
				continue
			}
			end = i
			break
		}
		if end < 0 {
			return nil, bad
		}
		name = strings.ReplaceAll(rng[1:end], "''", "'")
		cells = rng[end+1:]
		if cells != "" && !strings.HasPrefix(cells, "!") {
			return nil, bad
		}
		cells = strings.TrimPrefix(cells, "!")
	case strings.Contains(rng, "!"):
		i := strings.LastIndex(rng, "!")
		name, cells = rng[:i], rng[i+1:]
	default:
		// A tab's name alone, as the API reads one that names a tab.
		if t, err := r.tab(rng); err == nil && t.Title == rng {
			name, cells = rng, ""
		}
	}
	tab := r.Sheets[0].Properties
	if name != "" {
		t, err := r.tab(name)
		if err != nil {
			return nil, err
		}
		tab = t
	}
	out := map[string]any{"sheetId": tab.SheetID}
	if cells == "" {
		return out, nil
	}
	from, to, two := strings.Cut(cells, ":")
	if !two {
		to = from
	}
	a, b := cellRef.FindStringSubmatch(from), cellRef.FindStringSubmatch(to)
	if a == nil || b == nil || a[0] == "" || b[0] == "" {
		return nil, bad
	}
	// A single cell needs a column and a row; A:C and 2:5 need the same on
	// both ends.
	if !two && (a[1] == "" || a[2] == "") {
		return nil, bad
	}
	// Both ends have a column or neither does, as in 2:5; the end may
	// leave out the row, as in A2:C, but the start alone may not.
	if (a[1] == "") != (b[1] == "") || a[2] == "" && b[2] != "" {
		return nil, bad
	}
	if a[1] != "" {
		out["startColumnIndex"] = column(a[1]) - 1
	}
	if b[1] != "" {
		out["endColumnIndex"] = column(b[1])
	}
	if a[2] != "" {
		n, _ := strconv.Atoi(a[2])
		if n < 1 {
			return nil, bad
		}
		out["startRowIndex"] = n - 1
	}
	if b[2] != "" {
		n, _ := strconv.Atoi(b[2])
		if n < 1 {
			return nil, bad
		}
		out["endRowIndex"] = n
	}
	return out, nil
}

// column is a column's number, from 1 for A.
func column(letters string) int {
	n := 0
	for _, c := range strings.ToUpper(letters) {
		n = n*26 + int(c-'A'+1)
	}
	return n
}
