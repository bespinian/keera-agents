package xlsx

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/bespinian/keera-agents/internal/ooxml"
)

func TestSheets(t *testing.T) {
	// Made with LibreOffice Calc: dates, a formula, an empty row, a cell
	// of two lines, and a hidden sheet with a gap.
	data, err := os.ReadFile("testdata/budget.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	sheets, err := Sheets(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(sheets) != 2 {
		t.Fatalf("%d sheets", len(sheets))
	}
	want := "1\tItem\tAmount\tDate\tPaid\n" +
		"2\tRent\t1500\t2025-03-01\t1\n" +
		"3\tFood in Zürich\t420.1\t2025-03-14\t0\n" +
		"5\tTotal\t1920.1\t\ttwo lines\n"
	if s := sheets[0]; s.Name != "Budget" || s.Hidden || s.Rows != 4 || s.Cols != 4 || s.Text != want {
		t.Errorf("Budget = %+v", s)
	}
	if s := sheets[1]; s.Name != "Notes" || !s.Hidden || s.Rows != 2 || s.Cols != 3 || s.Text != "1\tChecked by Ada\n3\t\t\tRent\n" {
		t.Errorf("Notes = %+v", s)
	}
}

// workbook zips the parts of a workbook, with a sheet for each of sheets.
func workbook(t *testing.T, workbookPr, styles string, sheets ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	put := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	const rel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	// The main part is somewhere else than usual, and the sheets are
	// named by absolute paths, as some programs write them.
	put("_rels/.rels", `<Relationships><Relationship Id="r1" Type="`+rel+`officeDocument" Target="book/main.xml"/></Relationships>`)
	rels := `<Relationships>` +
		`<Relationship Id="s" Type="` + rel + `sharedStrings" Target="strings.xml"/>` +
		`<Relationship Id="st" Type="` + rel + `styles" Target="styles.xml"/>` +
		`<Relationship Id="c" Type="` + rel + `chartsheet" Target="chart.xml"/>`
	list := `<sheet name="Chart" r:id="c"/>`
	for i, body := range sheets {
		n := string(rune('1' + i))
		rels += `<Relationship Id="w` + n + `" Type="` + rel + `worksheet" Target="/book/sheet` + n + `.xml"/>`
		list += `<sheet name="S` + n + `" r:id="w` + n + `"/>`
		put("book/sheet"+n+".xml", `<worksheet><sheetData>`+body+`</sheetData></worksheet>`)
	}
	put("book/_rels/main.xml.rels", rels+`</Relationships>`)
	put("book/main.xml", `<workbook xmlns:r="`+rel+`">`+workbookPr+`<sheets>`+list+`</sheets></workbook>`)
	put("book/strings.xml", `<sst><si><t>plain</t></si><si><r><t>ri</t></r><r><rPr/><t>ch</t></r><rPh><t>phonetic</t></rPh></si></sst>`)
	put("book/styles.xml", styles)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const styles = `<styleSheet><numFmts>` +
	`<numFmt numFmtId="164" formatCode="&quot;Day&quot; 0"/>` +
	`<numFmt numFmtId="165" formatCode="[$-807]d. mmmm yyyy;@"/>` +
	`<numFmt numFmtId="166" formatCode="[h]:mm"/>` +
	`</numFmts>` +
	`<cellStyleXfs><xf numFmtId="14"/></cellStyleXfs>` +
	`<cellXfs><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="166"/><xf numFmtId="20"/><xf numFmtId="22"/></cellXfs>` +
	`</styleSheet>`

func TestCellValues(t *testing.T) {
	data := workbook(t, "", styles, `<row r="2">`+
		`<c r="A2" t="s"><v>0</v></c>`+
		`<c r="B2" t="s"><v>1</v></c>`+
		`<c r="C2" t="inlineStr"><is><t>in&#9;line</t></is></c>`+
		`<c r="D2" t="b"><v>1</v></c>`+
		`<c r="E2" t="e"><v>#DIV/0!</v></c>`+
		`<c r="F2" t="str"><f>A2&amp;"x"</f><v>plainx</v></c>`+
		`<c r="G2" t="s"><v>9</v></c>`+
		`<c r="H2"><v>0.30000000000000004</v></c>`+
		`</row>`+
		// Dates by style: built in, a custom format, its text in quotes
		// that is not a date, elapsed time, a time of day, both.
		`<row r="3"><c s="1"><v>45717</v></c><c s="3"><v>45717</v></c><c s="2"><v>5</v></c>`+
		`<c s="4"><v>1.5</v></c><c s="5"><v>0.5</v></c><c s="6"><v>45717.75</v></c><c s="1"><v>1</v></c><c s="1"><v>61</v></c></row>`+
		// Cells out of order, one twice.
		`<row><c r="C4"><v>3</v></c><c r="A4"><v>1</v></c><c r="C4"><v>4</v></c></row>`+
		`<row r="9"><c r="B9" s="1"/></row>`)
	sheets, err := Sheets(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(sheets) != 1 || sheets[0].Name != "S1" {
		t.Fatalf("sheets = %+v", sheets)
	}
	want := "2\tplain\trich\tin line\tTRUE\t#DIV/0!\tplainx\t\t0.3\n" +
		"3\t2025-03-01\t2025-03-01\t5\t1.5\t12:00\t2025-03-01 18:00\t1900-01-01\t1900-03-01\n" +
		"4\t1\t\t4\n"
	if s := sheets[0]; s.Text != want || s.Rows != 3 || s.Cols != 8 {
		t.Errorf("got %+v\nwant %q", s, want)
	}
}

func TestDate1904(t *testing.T) {
	data := workbook(t, `<workbookPr date1904="1"/>`, styles, `<row r="1"><c s="1"><v>1</v></c><c s="1"><v>366.25</v></c></row>`)
	sheets, err := Sheets(data)
	if err != nil || sheets[0].Text != "1\t1904-01-02\t1905-01-01 06:00\n" {
		t.Errorf("got %+v, %v", sheets, err)
	}
}

func TestSheetsRejects(t *testing.T) {
	// An OLE file: with a password, or an old .xls.
	ole := []byte("\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1")
	if _, err := Sheets(append(ole, "E\x00n\x00c\x00r\x00y\x00p\x00t\x00e\x00d\x00P\x00a\x00c\x00k\x00a\x00g\x00e\x00"...)); !errors.Is(err, ooxml.ErrEncrypted) {
		t.Errorf("encrypted: %v", err)
	}
	if _, err := Sheets(append(ole, "Workbook"...)); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("xls: %v", err)
	}
	if _, err := Sheets([]byte("PK\x03\x04junk")); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("junk: %v", err)
	}
	broken := workbook(t, "", styles, `<row><c><v>1</v></row>`)
	if _, err := Sheets(broken); !errors.Is(err, ooxml.ErrNotOOXML) {
		t.Errorf("broken: %v", err)
	}
}

func TestSheetsTooLarge(t *testing.T) {
	// Text past ooxml.MaxText stops the reading.
	row := `<row><c t="inlineStr"><is><t>` + strings.Repeat("x", 1<<20) + `</t></is></c></row>`
	data := workbook(t, "", styles, strings.Repeat(row, ooxml.MaxText>>20+1))
	if _, err := Sheets(data); !errors.Is(err, ooxml.ErrTooLarge) {
		t.Errorf("text: %v", err)
	}
}

func TestColumn(t *testing.T) {
	for n, want := range map[int]string{1: "A", 26: "Z", 27: "AA", 52: "AZ", 703: "AAA", maxCol: "XFD"} {
		if got := Column(n); got != want {
			t.Errorf("Column(%d) = %s, want %s", n, got, want)
		}
		if got := colOf(want + "12"); got != n {
			t.Errorf("colOf(%s12) = %d", want, got)
		}
	}
	if colOf("XFE1") != 0 || colOf("12") != 0 {
		t.Error("colOf out of range")
	}
}
