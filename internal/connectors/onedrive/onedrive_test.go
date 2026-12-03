package onedrive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/bespinian/keera-agents/internal/connectors"
)

const drive = "b!drive"

type fake struct {
	srv        *httptest.Server
	tokenCalls atomic.Int32
	mu         sync.Mutex
	items      map[string]string // id -> JSON
	content    map[string][]byte
	puts       []put
	deltaGone  bool
	searches   []string
	// sent is the last change asked for: "METHOD path", and its body.
	sent     string
	sentBody map[string]any
}

type put struct {
	path, contentType, body string
}

func docxFile(t *testing.T) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` +
		`<w:p><w:r><w:t>Hello</w:t></w:r><w:r><w:tab/><w:t xml:space="preserve"> world</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Second &amp; last</w:t></w:r></w:p></w:body></w:document>`))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newFake(t *testing.T) *fake {
	f := &fake{
		items: map[string]string{
			"TXT":  `{"id":"TXT","name":"notes.txt","size":5,"lastModifiedDateTime":"2026-10-02T10:00:00Z","webUrl":"https://x/notes","file":{"mimeType":"text/plain"}}`,
			"DOCX": `{"id":"DOCX","name":"Plan.docx","size":100,"file":{"mimeType":"application/vnd.openxmlformats-officedocument.wordprocessingml.document"}}`,
			"XLSX": `{"id":"XLSX","name":"Budget.xlsx","size":4,"file":{"mimeType":"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"}}`,
			"BIG":  `{"id":"BIG","name":"video.mp4","size":999999999,"file":{"mimeType":"video/mp4"}}`,
			"SUB":  `{"id":"SUB","name":"Archive","folder":{"childCount":1},"parentReference":{"id":"ROOTID"}}`,
			// Search finds these, in folders below SUB and beside it.
			"ROOTID": `{"id":"ROOTID","name":"root","folder":{}}`,
			"NESTED": `{"id":"NESTED","name":"2025","folder":{},"parentReference":{"id":"SUB"}}`,
			"OTHER":  `{"id":"OTHER","name":"Private","folder":{},"parentReference":{"id":"ROOTID"}}`,
		},
		content: map[string][]byte{"TXT": []byte("hello"), "DOCX": docxFile(t), "XLSX": []byte("PK\x03\x04")},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /login/{tenant}/oauth2/v2.0/token", func(w http.ResponseWriter, r *http.Request) {
		f.tokenCalls.Add(1)
		_ = r.ParseForm()
		if r.PathValue("tenant") != "tenant-1" || r.Form.Get("scope") != "https://graph.microsoft.com/.default" {
			t.Errorf("tenant %q scope %q", r.PathValue("tenant"), r.Form.Get("scope"))
		}
		if r.Form.Get("client_secret") != "pw" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided."}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"graph-token","expires_in":3600}`))
	})
	g := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer graph-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"code":"InvalidAuthenticationToken","message":"Access token is empty."}}`))
				return
			}
			if r.PathValue("drive") != drive {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"itemNotFound","message":"The resource could not be found."}}`))
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			h(w, r)
		}
	}
	mux.HandleFunc("GET /v1.0/drives/{drive}", g(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"b!drive","name":"Documents","driveType":"documentLibrary"}`))
	}))
	change := func(status int, answer string) http.HandlerFunc {
		return g(func(w http.ResponseWriter, r *http.Request) {
			f.sent, f.sentBody = r.Method+" "+strings.TrimPrefix(r.URL.Path, "/v1.0/drives/"+drive), nil
			_ = json.NewDecoder(r.Body).Decode(&f.sentBody)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(answer))
		})
	}
	mux.HandleFunc("PATCH /v1.0/drives/{drive}/items/TXT", change(200, `{"id":"TXT","name":"old notes.txt","file":{"mimeType":"text/plain"}}`))
	mux.HandleFunc("DELETE /v1.0/drives/{drive}/items/TXT", change(204, ``))
	mux.HandleFunc("POST /v1.0/drives/{drive}/items/SUB/children", change(201, `{"id":"NEWDIR","name":"2026","folder":{"childCount":0}}`))
	mux.HandleFunc("GET /v1.0/drives/{drive}/root", g(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":"ROOTID"}`))
	}))
	mux.HandleFunc("GET /v1.0/drives/{drive}/items/{id}/children", g(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "root" {
			_, _ = w.Write([]byte(`{"value":[]}`))
			return
		}
		if r.URL.Query().Get("$skiptoken") == "" {
			_, _ = w.Write([]byte(`{"value":[` + f.items["TXT"] + `,` + f.items["SUB"] + `],"@odata.nextLink":"http://` + r.Host + `/v1.0/drives/b!drive/items/root/children?$skiptoken=2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"value":[` + f.items["DOCX"] + `]}`))
	}))
	mux.HandleFunc("GET /v1.0/drives/{drive}/items/{id}", g(func(w http.ResponseWriter, r *http.Request) {
		it, ok := f.items[r.PathValue("id")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"itemNotFound","message":"The resource could not be found."}}`))
			return
		}
		_, _ = w.Write([]byte(it))
	}))
	mux.HandleFunc("GET /v1.0/drives/{drive}/items/{id}/{op}", g(func(w http.ResponseWriter, r *http.Request) {
		f.searches = append(f.searches, r.PathValue("id")+" "+r.PathValue("op"))
		if r.PathValue("op") == "search(q='forbidden')" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"accessDenied","message":"Access denied"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"value":[
			{"id":"DEEP","name":"Offerte.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"id":"NESTED","driveId":"b!drive"}},
			{"id":"SIDE","name":"Lohn.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"id":"OTHER","driveId":"b!drive"}},
			{"id":"TOP","name":"Notes.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"id":"ROOTID","driveId":"B!DRIVE"}},
			{"id":"ELSE","name":"Shared.pdf","file":{"mimeType":"application/pdf"},"parentReference":{"id":"X","driveId":"b!other"}},
			{"id":"REMOTE","name":"Remote.pdf","remoteItem":{"id":"R"}},
			{"id":"GONE","name":"Lost.pdf","file":{},"parentReference":{"id":"MISSING","driveId":"b!drive"}},
			{"id":"BAD","name":"Bad.pdf","file":{},"parentReference":{"id":"../x","driveId":"b!drive"}}
		]}`))
	}))
	mux.HandleFunc("GET /v1.0/drives/{drive}/items/{id}/content", g(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/download/"+r.PathValue("id"), http.StatusFound)
	}))
	mux.HandleFunc("GET /download/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_, _ = w.Write(f.content[r.PathValue("id")])
	})
	mux.HandleFunc("PUT /v1.0/drives/{drive}/items/{rest...}", g(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.puts = append(f.puts, put{r.URL.EscapedPath(), r.Header.Get("Content-Type"), string(b)})
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"NEW","name":"report.md","size":3,"file":{"mimeType":"text/markdown"}}`))
	}))
	mux.HandleFunc("GET /v1.0/drives/{drive}/root/delta", g(func(w http.ResponseWriter, r *http.Request) {
		base := "http://" + r.Host + "/v1.0/drives/b!drive/root/delta"
		q := r.URL.Query()
		switch {
		case q.Get("token") == "latest":
			_, _ = w.Write([]byte(`{"value":[],"@odata.deltaLink":"` + base + `?token=T1"}`))
		case q.Get("token") == "T1" && f.deltaGone:
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"error":{"code":"resyncRequired","message":"Resync required."}}`))
		case q.Get("token") == "T1":
			_, _ = w.Write([]byte(`{"value":[
				{"id":"ROOTID","name":"root","folder":{}},
				{"id":"TXT","name":"notes.txt","file":{"mimeType":"text/plain"},"parentReference":{"id":"ROOTID"},"lastModifiedDateTime":"2026-10-02T10:00:00Z"},
				{"id":"SUB","name":"Archive","folder":{},"parentReference":{"id":"ROOTID"}},
				{"id":"GONE","name":"old.txt","deleted":{"state":"deleted"},"parentReference":{"id":"ROOTID"}},
				{"id":"DEEP","name":"deep.txt","file":{"mimeType":"text/plain"},"parentReference":{"id":"SUB"}}
			],"@odata.nextLink":"` + base + `?token=T1b"}`))
		case q.Get("token") == "T1b":
			_, _ = w.Write([]byte(`{"value":[
				{"id":"TXT","name":"notes.txt","file":{"mimeType":"text/plain"},"parentReference":{"id":"ROOTID"},"lastModifiedDateTime":"2026-10-03T10:00:00Z"}
			],"@odata.deltaLink":"` + base + `?token=T2"}`))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) adapter() *Adapter {
	return New(connectors.Options{HTTP: f.srv.Client(), Endpoints: map[string]string{"login": f.srv.URL + "/login", "graph": f.srv.URL + "/v1.0"}})
}

func conn(secret, driveID string) connectors.Connection {
	return connectors.Connection{
		ID: "c1", Kind: connectors.OneDrive,
		Config:  map[string]string{"tenant_id": "tenant-1", "client_id": "client", "drive_id": driveID},
		Secrets: map[string]string{"client_secret": secret},
	}
}

func TestList(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	files, err := a.List(context.Background(), conn("pw", drive), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 || files[0].ID != "TXT" || files[0].WebURL != "https://x/notes" || files[0].MimeType != "text/plain" || !files[1].Folder || files[2].ID != "DOCX" {
		t.Errorf("files = %+v", files)
	}
	if f.tokenCalls.Load() != 1 {
		t.Errorf("token fetched %d times", f.tokenCalls.Load())
	}
	if _, err := a.List(context.Background(), conn("pw", drive), "../x"); err == nil {
		t.Error("bad id accepted")
	}
}

func TestRead(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	c := conn("pw", drive)
	file, b, err := a.Read(context.Background(), c, "TXT", connectors.MaxReadBytes)
	if err != nil || string(b) != "hello" || file.Name != "notes.txt" {
		t.Errorf("TXT = %+v %q %v", file, b, err)
	}
	file, b, err = a.Read(context.Background(), c, "DOCX", connectors.MaxReadBytes)
	if err != nil || string(b) != "Hello\t world\nSecond & last" || file.MimeType != "text/plain" {
		t.Errorf("DOCX = %+v %q %v", file, b, err)
	}
	// Other Office files come back as stored.
	if _, b, err = a.Read(context.Background(), c, "XLSX", connectors.MaxReadBytes); err != nil || string(b) != "PK\x03\x04" {
		t.Errorf("XLSX = %q %v", b, err)
	}
	for id, want := range map[string]string{"SUB": "is a folder", "BIG": "larger than 25 MiB", "NOPE": "itemNotFound"} {
		if _, _, err := a.Read(context.Background(), c, id, connectors.MaxReadBytes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", id, err)
		}
	}
}

func TestWrite(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	c := conn("pw", drive)
	file, err := a.Write(context.Background(), c, "SUB", "my report.md", "text/markdown", []byte("# r"))
	if err != nil || file.ID != "NEW" {
		t.Fatalf("Write = %+v, %v", file, err)
	}
	p := f.puts[0]
	if p.path != "/v1.0/drives/b%21drive/items/SUB:/my%20report.md:/content" || p.contentType != "text/markdown" || p.body != "# r" {
		t.Errorf("put = %+v", p)
	}
}

func TestChanges(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	c := conn("pw", drive)
	files, cursor, err := a.Changes(context.Background(), c, "", "")
	if err != nil || len(files) != 0 || !strings.HasSuffix(cursor, "token=T1") {
		t.Fatalf("start = %v %q %v", files, cursor, err)
	}
	files, next, err := a.Changes(context.Background(), c, "", cursor)
	if err != nil || !strings.HasSuffix(next, "token=T2") {
		t.Fatalf("changes = %q %v", next, err)
	}
	// Both changes to TXT are listed, across the two pages.
	if len(files) != 2 || files[0].ID != "TXT" || files[1].ID != "TXT" || files[1].Modified.Day() != 3 {
		t.Errorf("files = %+v", files)
	}
	files, _, err = a.Changes(context.Background(), c, "SUB", cursor)
	if err != nil || len(files) != 1 || files[0].ID != "DEEP" {
		t.Errorf("subfolder = %+v %v", files, err)
	}
	// A cursor that leaves Graph is refused, so the token stays on Graph.
	if _, _, err := a.Changes(context.Background(), c, "", "https://evil.example/v1.0/x"); err == nil {
		t.Error("foreign cursor accepted")
	}
	// A forgotten cursor starts over from now.
	f.deltaGone = true
	files, next, err = a.Changes(context.Background(), c, "", cursor)
	if err != nil || len(files) != 0 || !strings.HasSuffix(next, "token=T1") {
		t.Errorf("resync = %v %q %v", files, next, err)
	}
}

func TestCheck(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	if err := a.Check(context.Background(), conn("pw", drive)); err != nil {
		t.Fatal(err)
	}
	err := a.Check(context.Background(), conn("wrong", drive))
	if err == nil || !strings.Contains(err.Error(), "Microsoft refused the credentials (invalid_client") || strings.Contains(err.Error(), "wrong") {
		t.Errorf("err = %v", err)
	}
	err = a.Check(context.Background(), conn("pw", "b!other"))
	if err == nil || !strings.Contains(err.Error(), "itemNotFound") {
		t.Errorf("err = %v", err)
	}
	if err := a.Check(context.Background(), conn("pw", "")); err == nil || !strings.Contains(err.Error(), "drive ID is missing") {
		t.Errorf("err = %v", err)
	}
}

func TestDocxTextRejectsOtherZips(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = zw.Create("other.xml")
	_ = zw.Close()
	if _, err := docxText(buf.Bytes()); err == nil {
		t.Error("zip without a document accepted")
	}
	if _, err := docxText([]byte("not a zip")); err == nil {
		t.Error("garbage accepted")
	}
}

// A person's calls carry their token, in the drive the connector names,
// without signing in as the app.
func TestPerUser(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	user := conn("pw", drive)
	user.PerUser, user.Token = true, "graph-token"
	if files, err := a.List(context.Background(), user, ""); err != nil || len(files) != 3 {
		t.Fatalf("List = %+v, %v", files, err)
	}
	if n := f.tokenCalls.Load(); n != 0 {
		t.Errorf("signed in as the app %d times", n)
	}
	user.Token = ""
	if _, err := a.List(context.Background(), user, ""); err == nil {
		t.Error("a call for nobody passed")
	}
	u, err := a.SignInURL(user, "https://k/cb", "st", "ch")
	if err != nil || !strings.Contains(u, "/login/tenant-1/oauth2/v2.0/authorize?") || !strings.Contains(u, "Files.ReadWrite.All") {
		t.Errorf("SignInURL = %s, %v", u, err)
	}
}

func TestSearch(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	c := conn("pw", drive)
	ids := func(files []connectors.File) string {
		var out []string
		for _, file := range files {
			out = append(out, file.ID)
		}
		return strings.Join(out, ",")
	}

	// In a folder, only what is below it, however deep.
	files, err := a.Search(context.Background(), c, "SUB", "O'Brien: offer/2025")
	if err != nil || ids(files) != "DEEP" || files[0].Name != "Offerte.pdf" {
		t.Errorf("SUB = %q, %v", ids(files), err)
	}
	if len(f.searches) != 1 || f.searches[0] != "SUB search(q='O''Brien offer 2025')" {
		t.Errorf("searches = %q", f.searches)
	}

	// In the whole drive, everything in it, and nothing from elsewhere.
	files, err = a.Search(context.Background(), c, "", "offer")
	if err != nil || ids(files) != "DEEP,SIDE,TOP,GONE,BAD" {
		t.Errorf("root = %q, %v", ids(files), err)
	}

	if _, err := a.Search(context.Background(), c, "SUB", " /: "); err == nil {
		t.Error("empty query accepted")
	}
	if _, err := a.Search(context.Background(), c, "../x", "offer"); err == nil {
		t.Error("bad folder accepted")
	}
	if _, err := a.Search(context.Background(), c, "", "forbidden"); err == nil || !strings.Contains(err.Error(), "Sites.Selected") {
		t.Errorf("forbidden: %v", err)
	}
}

// A folder is checked when an agent is connected to it.
func TestCheckFolder(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	for folder, want := range map[string]string{"SUB": "", "TXT": "is a file", "NOPE": "no folder NOPE", "../x": "not a drive item id"} {
		err := a.CheckFolder(context.Background(), conn("pw", drive), folder)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckFolder(%s) = %v, want %q", folder, err, want)
		}
	}
}

// Files are moved by their parent, renamed, recycled; a folder is made.
func TestOrganize(t *testing.T) {
	f := newFake(t)
	a := f.adapter()
	ctx := context.Background()
	c := conn("pw", drive)
	moved, err := a.Move(ctx, c, "TXT", "", "old notes.txt")
	if err != nil || moved.Name != "old notes.txt" || f.sent != "PATCH /items/TXT" || f.sentBody["parentReference"] != nil {
		t.Fatalf("rename = %+v, %v, sent %s %v", moved, err, f.sent, f.sentBody)
	}
	// The root is given by its own id, which Graph wants as a parent.
	if _, err := a.Move(ctx, c, "TXT", "root", ""); err != nil {
		t.Fatal(err)
	}
	if p := f.sentBody["parentReference"].(map[string]any); p["id"] != "ROOTID" {
		t.Errorf("parent = %v", p)
	}
	dir, err := a.MakeFolder(ctx, c, "SUB", "2026")
	if err != nil || dir.ID != "NEWDIR" || !dir.Folder || f.sentBody["@microsoft.graph.conflictBehavior"] != "fail" {
		t.Fatalf("MakeFolder = %+v, %v, sent %v", dir, err, f.sentBody)
	}
	if err := a.Delete(ctx, c, "TXT"); err != nil || f.sent != "DELETE /items/TXT" {
		t.Fatalf("Delete = %v, sent %s", err, f.sent)
	}
	if err := a.Delete(ctx, c, ""); err == nil {
		t.Error("the root was deleted")
	}
}
