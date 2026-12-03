package s3

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/sigv4"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

const region = "eu-test-1"

type object struct {
	body     string
	ctype    string
	modified time.Time
}

// fake is an S3-compatible store with the buckets docs and other.
type fake struct {
	t       *testing.T
	srv     *httptest.Server
	now     time.Time
	objects map[string]object
	// page is how many entries a listing returns at once.
	page int
	// noListBuckets refuses ListBuckets, as keys kept to one bucket are.
	noListBuckets bool
}

func newFake(t *testing.T) (*fake, *Adapter) {
	f := &fake{
		t: t, now: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
		objects: map[string]object{}, page: 1000,
	}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	a := New(connectors.Options{HTTP: f.srv.Client()})
	a.now = func() time.Time { return f.now }
	return f, a
}

func (f *fake) put(key, body string, modified time.Time) {
	f.objects[key] = object{body: body, ctype: "binary/octet-stream", modified: modified}
}

func (f *fake) conn(bucket string) connectors.Connection {
	return connectors.Connection{
		Kind:    connectors.S3,
		Config:  map[string]string{"endpoint": f.srv.URL, "region": region, "bucket": bucket, "access_key_id": "AKIDTEST"},
		Secrets: map[string]string{"secret_access_key": "secret"},
	}
}

func s3Error(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<Error><Code>%s</Code><Message>%s happened</Message></Error>`, code, code)
}

// verify checks a request's signature as S3 does.
func (f *fake) verify(w http.ResponseWriter, r *http.Request, body []byte) bool {
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), sigv4.Algorithm+" ")
	parts := map[string]string{}
	for p := range strings.SplitSeq(auth, ", ") {
		k, v, _ := strings.Cut(p, "=")
		parts[k] = v
	}
	cred := strings.Split(parts["Credential"], "/")
	switch {
	case !ok || len(cred) != 5:
		s3Error(w, http.StatusForbidden, "AccessDenied")
		return false
	case cred[0] != "AKIDTEST":
		s3Error(w, http.StatusForbidden, "InvalidAccessKeyId")
		return false
	case cred[2] != region || cred[3] != "s3":
		s3Error(w, http.StatusBadRequest, "AuthorizationHeaderMalformed")
		return false
	}
	at, _ := time.Parse(sigv4.DateFormat, r.Header.Get("X-Amz-Date"))
	want := sigv4.Signature(r, strings.Split(parts["SignedHeaders"], ";"), sigv4.HexSHA256(body), "secret", region, "s3", at)
	if parts["Signature"] != want || r.Header.Get("X-Amz-Content-Sha256") != sigv4.HexSHA256(body) {
		s3Error(w, http.StatusForbidden, "SignatureDoesNotMatch")
		return false
	}
	return true
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if !f.verify(w, r, body) {
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	switch {
	case bucket == "":
		if f.noListBuckets {
			s3Error(w, http.StatusForbidden, "AccessDenied")
			return
		}
		_, _ = io.WriteString(w, `<ListAllMyBucketsResult><Buckets>`+
			`<Bucket><Name>docs</Name><CreationDate>2026-01-02T03:04:05.000Z</CreationDate></Bucket>`+
			`<Bucket><Name>other</Name><CreationDate>2026-01-02T03:04:05.000Z</CreationDate></Bucket>`+
			`</Buckets></ListAllMyBucketsResult>`)
	case bucket != "docs" && bucket != "other":
		s3Error(w, http.StatusNotFound, "NoSuchBucket")
	case key == "" && r.Method == http.MethodGet:
		f.list(w, r, bucket)
	case r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") != "":
		// The source is encoded as S3 expects it: the path, escaped.
		src, err := url.PathUnescape(strings.TrimPrefix(r.Header.Get("X-Amz-Copy-Source"), "/"))
		o, ok := f.objects[src]
		if err != nil || !ok {
			s3Error(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		o.modified = f.now
		f.objects[bucket+"/"+key] = o
	case r.Method == http.MethodPut:
		f.objects[bucket+"/"+key] = object{body: string(body), ctype: r.Header.Get("Content-Type"), modified: f.now}
	case r.Method == http.MethodDelete:
		delete(f.objects, bucket+"/"+key)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		o, ok := f.objects[bucket+"/"+key]
		if !ok {
			s3Error(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		w.Header().Set("Content-Type", o.ctype)
		w.Header().Set("Last-Modified", o.modified.UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(o.body)))
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, o.body)
		}
	default:
		s3Error(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

// list is ListObjectsV2 with a delimiter of "/", in pages of f.page.
func (f *fake) list(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	if q.Get("list-type") != "2" {
		f.t.Errorf("list-type = %q", q.Get("list-type"))
	}
	prefix := q.Get("prefix")
	type entry struct {
		key    string
		folder bool
	}
	var entries []entry
	seen := map[string]bool{}
	for k := range f.objects {
		rest, ok := strings.CutPrefix(k, bucket+"/"+prefix)
		if !ok {
			continue
		}
		if q.Get("delimiter") == "/" {
			if i := strings.Index(rest, "/"); i >= 0 {
				if p := prefix + rest[:i+1]; !seen[p] {
					seen[p] = true
					entries = append(entries, entry{p, true})
				}
				continue
			}
		}
		entries = append(entries, entry{prefix + rest, false})
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.key, b.key) })
	from, _ := strconv.Atoi(q.Get("continuation-token"))
	page := f.page
	if n, _ := strconv.Atoi(q.Get("max-keys")); n > 0 {
		page = min(page, n)
	}
	to := min(from+page, len(entries))
	var b strings.Builder
	b.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	for _, e := range entries[from:to] {
		if e.folder {
			fmt.Fprintf(&b, `<CommonPrefixes><Prefix>%s</Prefix></CommonPrefixes>`, e.key)
			continue
		}
		o := f.objects[bucket+"/"+e.key]
		fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified></Contents>`,
			e.key, len(o.body), o.modified.UTC().Format("2006-01-02T15:04:05.000Z"))
	}
	if to < len(entries) {
		fmt.Fprintf(&b, `<IsTruncated>true</IsTruncated><NextContinuationToken>%d</NextContinuationToken>`, to)
	}
	b.WriteString(`</ListBucketResult>`)
	_, _ = io.WriteString(w, b.String())
}

func TestCheck(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	if err := a.Check(ctx, f.conn("")); err != nil {
		t.Fatalf("check = %v", err)
	}
	if err := a.Check(ctx, f.conn("docs")); err != nil {
		t.Fatalf("check with a bucket = %v", err)
	}
	if err := a.Check(ctx, f.conn("missing")); err == nil || !strings.Contains(err.Error(), "bucket does not exist") {
		t.Fatalf("missing bucket = %v", err)
	}
	f.noListBuckets = true
	if err := a.Check(ctx, f.conn("")); err == nil || !strings.Contains(err.Error(), "name the bucket") {
		t.Fatalf("no ListBuckets = %v", err)
	}
	wrong := f.conn("docs")
	wrong.Secrets["secret_access_key"] = "wrong"
	if err := a.Check(ctx, wrong); err == nil || !strings.Contains(err.Error(), "secret access key does not belong") {
		t.Fatalf("wrong secret = %v", err)
	}
	unknown := f.conn("docs")
	unknown.Config["access_key_id"] = "AKIDOTHER"
	if err := a.Check(ctx, unknown); err == nil || !strings.Contains(err.Error(), "does not know the access key") {
		t.Fatalf("unknown key = %v", err)
	}
}

func TestSettings(t *testing.T) {
	f, _ := newFake(t)
	for name, change := range map[string]func(c connectors.Connection){
		"plain http":  func(c connectors.Connection) { c.Config["endpoint"] = "http://minio.example.com" },
		"no endpoint": func(c connectors.Connection) { c.Config["endpoint"] = "" },
		"query":       func(c connectors.Connection) { c.Config["endpoint"] = "https://minio.example.com/?x=1" },
		"no secret":   func(c connectors.Connection) { c.Secrets["secret_access_key"] = "" },
		"bad bucket":  func(c connectors.Connection) { c.Config["bucket"] = "a/b" },
		"bad region":  func(c connectors.Connection) { c.Config["region"] = "eu central" },
	} {
		c := f.conn("")
		change(c)
		if _, err := settingsOf(c); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	c := f.conn("")
	c.Config["region"] = ""
	if s, err := settingsOf(c); err != nil || s.region != defaultRegion {
		t.Fatalf("default region = %q, %v", s.region, err)
	}
}

func TestList(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 8, 0, 0, 123e6, time.UTC)
	f.put("docs/a.txt", "hello", at)
	f.put("docs/reports/", "", at)
	f.put("docs/reports/q1 ü.csv", "x,y", at)
	f.put("docs/reports/2026/deep.txt", "deep", at)
	f.put("other/b.txt", "b", at)

	top, err := a.List(ctx, f.conn(""), "")
	if err != nil || len(top) != 2 || top[0].ID != "docs/" || !top[0].Folder {
		t.Fatalf("top = %+v, %v", top, err)
	}
	f.page = 1
	files, err := a.List(ctx, f.conn(""), "docs/reports")
	if err != nil {
		t.Fatal(err)
	}
	want := []connectors.File{
		{ID: "docs/reports/2026/", Name: "2026", Folder: true},
		{ID: "docs/reports/q1 ü.csv", Name: "q1 ü.csv", MimeType: "text/csv; charset=utf-8", Size: 3, Modified: at.Truncate(time.Second)},
	}
	if !slices.Equal(files, want) {
		t.Fatalf("files =\n%+v\nwant\n%+v", files, want)
	}

	// A connector kept to one bucket shows it alone, and nothing else.
	kept := f.conn("docs")
	if top, err := a.List(ctx, kept, ""); err != nil || len(top) != 1 || top[0].ID != "docs/" {
		t.Fatalf("kept top = %+v, %v", top, err)
	}
	if _, err := a.List(ctx, kept, "other/"); err == nil || !strings.Contains(err.Error(), "only the bucket docs") {
		t.Fatalf("other bucket = %v", err)
	}
	for _, id := range []string{"/docs/", "docs/../other/", "docs/a/./b/", "a b/"} {
		if _, err := a.List(ctx, f.conn(""), id); err == nil {
			t.Errorf("%q: no error", id)
		}
	}
}

func TestReadAndWrite(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	f.put("docs/notes.md", "# Notes", f.now.Add(-time.Hour))

	file, b, err := a.Read(ctx, f.conn(""), "docs/notes.md", 1<<20)
	if err != nil || string(b) != "# Notes" || file.Name != "notes.md" || file.Size != 7 ||
		!file.Modified.Equal(f.now.Add(-time.Hour)) {
		t.Fatalf("read = %+v, %q, %v", file, b, err)
	}
	file, _, err = a.Read(ctx, f.conn(""), "docs/notes.md", 3)
	if err == nil || file.Size != 7 {
		t.Fatalf("too large = %+v, %v", file, err)
	}
	if _, _, err := a.Read(ctx, f.conn(""), "docs/missing.md", 1<<20); web.Status(err) != http.StatusNotFound {
		t.Fatalf("missing = %v", err)
	}
	if _, _, err := a.Read(ctx, f.conn(""), "docs/reports/", 1<<20); err == nil {
		t.Fatal("read a folder")
	}

	f.now = f.now.Add(1500 * time.Millisecond)
	file, err = a.Write(ctx, f.conn(""), "docs/out", "summary.txt", "text/plain", []byte("done"))
	if err != nil {
		t.Fatal(err)
	}
	o := f.objects["docs/out/summary.txt"]
	if o.body != "done" || o.ctype != "text/plain" {
		t.Fatalf("stored = %+v", o)
	}
	// The time is S3's, to the second, as a watch lists it.
	if file.ID != "docs/out/summary.txt" || !file.Modified.Equal(f.now.Truncate(time.Second)) || file.Size != 4 {
		t.Fatalf("written = %+v", file)
	}
	if _, err := a.Write(ctx, f.conn(""), "docs/out/", "..", "text/plain", []byte("x")); err == nil {
		t.Fatal("wrote ..")
	}
}

func TestChanges(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	c := f.conn("")
	f.put("docs/in/old.txt", "old", f.now.Add(-time.Hour))
	f.put("docs/in/sub/deep.txt", "deep", f.now)

	files, cursor, err := a.Changes(ctx, c, "docs/in/", "")
	if err != nil || len(files) != 0 {
		t.Fatalf("start = %v, %v", files, err)
	}
	start := f.now.Add(-time.Hour).Unix()
	if want := formatCursor(start, start); cursor != want {
		t.Fatalf("cursor = %s, want %s", cursor, want)
	}

	f.put("docs/in/new.txt", "new", f.now.Add(time.Minute))
	f.put("docs/in/newer.txt", "newer", f.now.Add(2*time.Minute))
	files, cursor, err = a.Changes(ctx, c, "docs/in/", cursor)
	if err != nil || len(files) != 2 || files[0].Name != "new.txt" || files[1].Name != "newer.txt" {
		t.Fatalf("changes = %+v, %v", files, err)
	}
	seen := f.now.Add(2 * time.Minute).Unix()
	if want := formatCursor(start, seen); cursor != want {
		t.Fatalf("cursor = %s, want %s", cursor, want)
	}

	// A large upload that started earlier and finished now is found, within
	// the overlap; what is older is not.
	f.put("docs/in/slow.bin", "slow", f.now.Add(-5*time.Minute))
	f.put("docs/in/stale.txt", "stale", f.now.Add(-30*time.Minute))
	files, _, err = a.Changes(ctx, c, "docs/in/", cursor)
	var names []string
	for _, file := range files {
		names = append(names, file.Name)
	}
	if err != nil || !slices.Equal(names, []string{"slow.bin", "new.txt", "newer.txt"}) {
		t.Fatalf("overlap = %v, %v", names, err)
	}

	// A cursor it cannot read starts again.
	if files, _, err := a.Changes(ctx, c, "docs/in/", "garbage"); err != nil || len(files) != 0 {
		t.Fatalf("garbage cursor = %v, %v", files, err)
	}
}

func TestErrors(t *testing.T) {
	s := settings{label: "S3 at x"}
	err := s.apiError(http.StatusBadRequest, []byte(`<Error><Code>AuthorizationHeaderMalformed</Code><Region>eu-west-1</Region></Error>`))
	if !strings.Contains(err.Error(), "expects the region eu-west-1") || web.Status(err) != http.StatusBadRequest {
		t.Fatalf("region error = %v", err)
	}
	if err := s.apiError(http.StatusMovedPermanently, nil); !strings.Contains(err.Error(), "another endpoint") ||
		web.Status(err) != http.StatusMovedPermanently {
		t.Fatalf("redirect error = %v", err)
	}
}

// A folder's bucket is checked when an agent is connected to it; the
// folder may still be empty.
func TestCheckFolder(t *testing.T) {
	f, a := newFake(t)
	for folder, want := range map[string]string{"docs/new/": "", "docs/": "", "gone/x/": "NoSuchBucket"} {
		err := a.CheckFolder(context.Background(), f.conn(""), folder)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckFolder(%s) = %v, want %q", folder, err, want)
		}
	}
}

// A watch that cannot read its whole folder says so, rather than miss new
// files that sort after the ones it read.
func TestChangesTooMany(t *testing.T) {
	f, a := newFake(t)
	at := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	for i := range maxWatchPages + 1 {
		f.put(fmt.Sprintf("docs/in/%03d.txt", i), "x", at)
	}
	f.page = 1
	if _, _, err := a.Changes(context.Background(), f.conn(""), "docs/in/", "1:1"); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("err = %v", err)
	}
}

// Files are moved by copy and delete, renamed in place, deleted, and found
// by name in the folders inside a folder.
func TestOrganize(t *testing.T) {
	f, a := newFake(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	f.put("docs/in/invoice ü 7.pdf", "pdf", at)
	f.put("docs/in/notes.txt", "n", at.Add(time.Hour))
	c := f.conn("")

	dir, err := a.MakeFolder(ctx, c, "docs/in/", "2026")
	if err != nil || dir.ID != "docs/in/2026/" || !dir.Folder {
		t.Fatalf("MakeFolder = %+v, %v", dir, err)
	}
	moved, err := a.Move(ctx, c, "docs/in/invoice ü 7.pdf", "docs/in/2026/", "")
	if err != nil || moved.ID != "docs/in/2026/invoice ü 7.pdf" {
		t.Fatalf("Move = %+v, %v", moved, err)
	}
	if _, ok := f.objects["docs/in/invoice ü 7.pdf"]; ok || f.objects["docs/in/2026/invoice ü 7.pdf"].body != "pdf" {
		t.Fatalf("objects = %v", f.objects)
	}
	renamed, err := a.Move(ctx, c, "docs/in/notes.txt", "", "old notes.txt")
	if err != nil || renamed.ID != "docs/in/old notes.txt" {
		t.Fatalf("rename = %+v, %v", renamed, err)
	}
	if _, err := a.Move(ctx, c, "docs/in/2026/", "docs/", ""); err == nil {
		t.Error("a folder was moved")
	}

	found, err := a.Search(ctx, c, "docs/in/", "INVOICE 7")
	if err != nil || len(found) != 1 || found[0].ID != "docs/in/2026/invoice ü 7.pdf" {
		t.Fatalf("Search = %+v, %v", found, err)
	}
	if found, _ := a.Search(ctx, c, "docs/other/", "invoice"); len(found) != 0 {
		t.Errorf("found outside the folder: %+v", found)
	}

	if err := a.Delete(ctx, c, "docs/in/old notes.txt"); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.objects["docs/in/old notes.txt"]; ok {
		t.Error("not deleted")
	}
	if err := a.Delete(ctx, c, "docs/in/2026/"); err == nil {
		t.Error("a folder was deleted")
	}
}
