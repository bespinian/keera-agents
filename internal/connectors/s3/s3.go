// Package s3 lets agents work in the buckets of any S3-compatible store,
// such as MinIO, Cloudflare R2, Wasabi, Hetzner, Exoscale or Amazon S3
// itself: they watch folders for new files, and read and write files. It
// signs requests itself, with Signature Version 4.
//
// S3 has folders only as the prefixes of keys. A folder's id is its bucket
// and prefix, such as invoices/2026/ for 2026/ in the bucket invoices, and a
// file's id is its bucket and key. Buckets are reached by path, as
// {endpoint}/{bucket}/{key}, which every such store takes.
//
// S3 has no feed of changes, so a watch lists its folder each time.
package s3

import (
	"cmp"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/sigv4"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

const (
	// defaultRegion is what MinIO and most other stores sign for.
	defaultRegion = "us-east-1"
	// maxPages bounds one listing, in pages of 1000 keys. S3 has no feed of
	// changes, so a watch lists its whole folder each time, up to
	// maxWatchPages.
	maxPages      = 20
	maxWatchPages = 100
	maxKey        = 1024
	// overlap is how far back a watch looks again each time. S3 dates an
	// upload by when it started, so a large one can finish after a check
	// with an older time. A file seen twice gives no second task: a watch
	// makes one task per file.
	overlap     = 15 * time.Minute
	maxResponse = 16 << 20
)

var (
	// validBucket is laxer than Amazon's rules, as some stores are.
	validBucket = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	validRegion = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

type Adapter struct {
	hc  *http.Client
	now func() time.Time
}

func New(opts connectors.Options) *Adapter {
	hc := *web.Client(opts)
	// A redirect goes to a host the signature does not hold for, and the
	// endpoint is a connection's setting.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Adapter{hc: &hc, now: time.Now}
}

func (a *Adapter) Descriptor() connectors.Descriptor {
	return connectors.Descriptor{
		Kind:     connectors.S3,
		Label:    "S3 storage",
		Vendor:   "Generic",
		Category: "Files",
		Summary: "Agents watch folders in S3 buckets for new files, and read and write files in them, " +
			"on MinIO, Cloudflare R2, Amazon S3 or any other S3-compatible store.",
		Fields: []connectors.Field{
			{
				Name: "endpoint", Label: "Endpoint URL", Required: true, Endpoint: true,
				Help: "The store's S3 address, such as https://minio.example.com, " +
					"https://ACCOUNT.r2.cloudflarestorage.com or https://s3.eu-central-1.amazonaws.com.",
			},
			{
				Name: "region", Label: "Region",
				Help: "The region requests are signed for, such as eu-central-1. Empty for us-east-1, which MinIO takes. " +
					"Cloudflare R2 takes auto.",
			},
			{
				Name: "bucket", Label: "Bucket",
				Help: "Optional: the one bucket agents may use. Empty for every bucket the key may list.",
			},
			{Name: "access_key_id", Label: "Access key ID", Required: true},
			{Name: "secret_access_key", Label: "Secret access key", Secret: true, Required: true},
		},
		Setup: "1. On the store, create an access key for a user or service account made for your agents.\n" +
			"2. Let it list and read objects in the buckets agents use. Only if agents may write files, " +
			"also let it write objects, in just the buckets or folders they may change. On Amazon S3 these are " +
			"`s3:ListBucket`, `s3:GetObject` and `s3:PutObject`, and `s3:ListAllMyBuckets` unless you name a bucket.\n" +
			"3. Enter the store's endpoint, its region and the key. Name a bucket to keep agents to it, " +
			"or when the key may not list buckets.",
		TargetLabel: "Folder",
		TargetHelp:  "A bucket and a folder in it, such as invoices/2026/, or a bucket alone, such as invoices/.",
	}
}

// settings are what a call is made with.
type settings struct {
	base, region, bucket string
	creds                sigv4.Creds
	// label names the store in errors.
	label string
}

func settingsOf(conn connectors.Connection) (settings, error) {
	base := strings.TrimRight(web.Value(conn, "endpoint"), "/")
	if base == "" {
		return settings{}, errors.New("the endpoint is missing")
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return settings{}, errors.New("the endpoint must be an https:// address, such as https://minio.example.com")
	}
	s := settings{
		base:   base,
		region: cmp.Or(web.Value(conn, "region"), defaultRegion),
		bucket: web.Value(conn, "bucket"),
		creds:  sigv4.Creds{ID: web.Value(conn, "access_key_id"), Secret: web.Value(conn, "secret_access_key")},
		label:  "S3 at " + u.Host,
	}
	switch {
	case s.creds.ID == "" || s.creds.Secret == "":
		return s, errors.New("the access key ID and the secret access key are both needed")
	case !validRegion.MatchString(s.region):
		return s, fmt.Errorf("%q is not a region; write one such as eu-central-1", web.Short(s.region, 70))
	case s.bucket != "" && !validBucket.MatchString(s.bucket):
		return s, fmt.Errorf("%q is not a bucket's name", web.Short(s.bucket, 70))
	}
	return s, nil
}

// place is a folder or a file: a bucket, and a prefix or key in it.
type place struct {
	bucket, key string
}

func (p place) id() string { return p.bucket + "/" + p.key }

// parse reads an id, and checks the connection may reach its bucket.
func (s settings) parse(id string) (place, error) {
	bucket, key, _ := strings.Cut(id, "/")
	switch {
	case !validBucket.MatchString(bucket):
		return place{}, fmt.Errorf("%q is not a folder or file in S3; its id starts with the bucket, as in invoices/2026/",
			web.Short(id, 80))
	case s.bucket != "" && bucket != s.bucket:
		return place{}, fmt.Errorf("this connector reaches only the bucket %s", s.bucket)
	case len(key) > maxKey:
		return place{}, fmt.Errorf("S3 keys are at most %d bytes long", maxKey)
	case !utf8.ValidString(key):
		return place{}, errors.New("S3 keys must be UTF-8")
	}
	// A server or proxy may resolve them, and reach outside the folder.
	for part := range strings.SplitSeq(key, "/") {
		if part == "." || part == ".." {
			return place{}, fmt.Errorf("%q has . or .. in its path", web.Short(id, 80))
		}
	}
	return place{bucket: bucket, key: key}, nil
}

// folder reads a folder's id. Its prefix is empty or ends in a slash.
func (s settings) folder(id string) (place, error) {
	p, err := s.parse(id)
	if err == nil && p.key != "" && !strings.HasSuffix(p.key, "/") {
		p.key += "/"
	}
	return p, err
}

// url is where p is, by path.
func (s settings) url(p place, q url.Values) string {
	u := s.base + sigv4.URIEncode("/"+p.bucket, true)
	if p.key != "" {
		u += sigv4.URIEncode("/"+p.key, true)
	}
	if len(q) > 0 {
		u += "?" + sigv4.EncodeQuery(q)
	}
	return u
}

// request makes a signed request. header must hold every header to send.
func (a *Adapter) request(ctx context.Context, s settings, method, u string, body []byte, header http.Header) (*http.Request, error) {
	return sigv4.NewRequest(ctx, method, u, body, header, s.creds, s.region, "s3", a.now())
}

// send makes a signed request and returns a 2xx answer, as web.Send does.
func (a *Adapter) send(ctx context.Context, s settings, method, u string, body []byte, header http.Header,
	fail func(status int, body []byte) error,
) (*http.Response, error) {
	req, err := a.request(ctx, s, method, u, body, header)
	if err != nil {
		return nil, err
	}
	return web.Send(a.hc, req, s.label, fail)
}

func (a *Adapter) getXML(ctx context.Context, s settings, u string, out any) error {
	req, err := a.request(ctx, s, http.MethodGet, u, nil, nil)
	if err != nil {
		return err
	}
	b, err := web.Do(a.hc, req, s.label, maxResponse, s.apiError)
	if err != nil {
		return err
	}
	if err := xml.Unmarshal(b, out); err != nil {
		return fmt.Errorf("could not read the answer of %s: %w", s.label, err)
	}
	return nil
}

// apiError reads S3's error, and says what to do about the common ones.
func (s settings) apiError(status int, body []byte) error {
	var e struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
		Region  string `xml:"Region"`
	}
	_ = xml.Unmarshal(body, &e)
	err := &web.APIError{Service: s.label, Status: status, Code: e.Code, Message: e.Message}
	switch {
	case e.Code == "InvalidAccessKeyId":
		return fmt.Errorf("the store does not know the access key ID (%w)", err)
	case e.Code == "SignatureDoesNotMatch":
		return fmt.Errorf("the secret access key does not belong to the access key ID (%w)", err)
	case e.Code == "NoSuchBucket":
		return fmt.Errorf("the bucket does not exist (%w)", err)
	case e.Code == "AuthorizationHeaderMalformed" && e.Region != "":
		return fmt.Errorf("the store expects the region %s (%w)", e.Region, err)
	case status == http.StatusMovedPermanently || e.Code == "PermanentRedirect":
		return fmt.Errorf("the bucket is at another endpoint, such as in another region (%w)", err)
	}
	return err
}

func (a *Adapter) Check(ctx context.Context, conn connectors.Connection) error {
	s, err := settingsOf(conn)
	if err != nil {
		return err
	}
	if s.bucket == "" {
		_, err := a.buckets(ctx, s)
		return err
	}
	var out struct{}
	return a.getXML(ctx, s, s.url(place{bucket: s.bucket}, url.Values{"list-type": {"2"}, "max-keys": {"1"}}), &out)
}

// buckets lists the buckets as folders: the connection's bucket, or every
// one the key may list.
func (a *Adapter) buckets(ctx context.Context, s settings) ([]connectors.File, error) {
	if s.bucket != "" {
		return []connectors.File{{ID: s.bucket + "/", Name: s.bucket, Folder: true}}, nil
	}
	var r struct {
		Buckets []struct {
			Name    string    `xml:"Name"`
			Created time.Time `xml:"CreationDate"`
		} `xml:"Buckets>Bucket"`
	}
	err := a.getXML(ctx, s, s.base+"/", &r)
	if web.Status(err) == http.StatusForbidden {
		return nil, fmt.Errorf("the key may not list buckets; name the bucket agents use in the connector's settings (%w)", err)
	}
	if err != nil {
		return nil, err
	}
	out := []connectors.File{}
	for _, b := range r.Buckets {
		if validBucket.MatchString(b.Name) {
			out = append(out, connectors.File{ID: b.Name + "/", Name: b.Name, Modified: b.Created, Folder: true})
		}
	}
	return out, nil
}

// fileOf is the object at key. S3 lists times to the millisecond and sends
// them in headers to the second, so they are kept to the second: a watch
// compares them with the time of the agent's own writes.
func fileOf(bucket, key string, size int64, modified time.Time, contentType string) connectors.File {
	return connectors.File{
		ID: bucket + "/" + key, Name: path.Base(key), MimeType: mimeOf(key, contentType),
		Size: max(size, 0), Modified: modified.UTC().Truncate(time.Second),
	}
}

// mimeOf is the content type stored, or one guessed from the name when
// the store has none.
func mimeOf(key, stored string) string {
	if stored != "" && stored != "application/octet-stream" && stored != "binary/octet-stream" {
		return stored
	}
	return cmp.Or(mime.TypeByExtension(path.Ext(key)), stored, "application/octet-stream")
}

// CheckFolder checks that the key may list the folder's bucket. The folder
// itself may hold nothing yet: in S3, a folder is only a prefix.
func (a *Adapter) CheckFolder(ctx context.Context, conn connectors.Connection, folder string) error {
	s, err := settingsOf(conn)
	if err != nil {
		return err
	}
	p, err := s.folder(folder)
	if err != nil {
		return err
	}
	q := url.Values{"list-type": {"2"}, "max-keys": {"1"}}
	if p.key != "" {
		q.Set("prefix", p.key)
	}
	var out struct{}
	if err := a.getXML(ctx, s, s.url(place{bucket: p.bucket}, q), &out); err != nil {
		return fmt.Errorf("s3: listing %s: %w", p.bucket, err)
	}
	return nil
}

func (a *Adapter) List(ctx context.Context, conn connectors.Connection, folder string) ([]connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return nil, err
	}
	if folder == "" {
		return a.buckets(ctx, s)
	}
	p, err := s.folder(folder)
	if err != nil {
		return nil, err
	}
	files, _, err := a.list(ctx, s, p, maxPages)
	return files, err
}

// list lists the files and folders directly in the folder p, in up to
// pages pages, and says whether there were more.
func (a *Adapter) list(ctx context.Context, s settings, p place, pages int) ([]connectors.File, bool, error) {
	q := url.Values{"list-type": {"2"}, "delimiter": {"/"}}
	if p.key != "" {
		q.Set("prefix", p.key)
	}
	out := []connectors.File{}
	for range pages {
		var r struct {
			Contents []struct {
				Key      string    `xml:"Key"`
				Size     int64     `xml:"Size"`
				Modified time.Time `xml:"LastModified"`
			} `xml:"Contents"`
			Prefixes  []string `xml:"CommonPrefixes>Prefix"`
			Truncated bool     `xml:"IsTruncated"`
			Next      string   `xml:"NextContinuationToken"`
		}
		if err := a.getXML(ctx, s, s.url(place{bucket: p.bucket}, q), &r); err != nil {
			return nil, false, fmt.Errorf("s3: listing the folder: %w", err)
		}
		for _, pre := range r.Prefixes {
			name := strings.TrimSuffix(strings.TrimPrefix(pre, p.key), "/")
			out = append(out, connectors.File{ID: p.bucket + "/" + pre, Name: name, Folder: true})
		}
		for _, c := range r.Contents {
			// An empty object named as the folder marks it in some tools.
			if c.Key == p.key {
				continue
			}
			out = append(out, fileOf(p.bucket, c.Key, c.Size, c.Modified, ""))
		}
		if !r.Truncated || r.Next == "" {
			return out, false, nil
		}
		q.Set("continuation-token", r.Next)
	}
	return out, true, nil
}

func (a *Adapter) Read(ctx context.Context, conn connectors.Connection, id string, limit int64) (connectors.File, []byte, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, nil, err
	}
	p, err := s.parse(id)
	if err != nil {
		return connectors.File{}, nil, err
	}
	if p.key == "" || strings.HasSuffix(p.key, "/") {
		return connectors.File{}, nil, fmt.Errorf("s3: %s is a folder", web.Short(id, 80))
	}
	resp, err := a.send(ctx, s, http.MethodGet, s.url(p, nil), nil, nil, func(status int, b []byte) error {
		return fmt.Errorf("s3: reading the file: %w", s.apiError(status, b))
	})
	if err != nil {
		return connectors.File{}, nil, err
	}
	modified, _ := http.ParseTime(resp.Header.Get("Last-Modified"))
	f := fileOf(p.bucket, p.key, resp.ContentLength, modified, resp.Header.Get("Content-Type"))
	if resp.ContentLength > limit {
		_ = resp.Body.Close()
		return f, nil, web.FileTooLarge("s3", f.Name, limit)
	}
	b, err := web.ReadBody(resp, limit)
	if errors.Is(err, web.ErrTooLarge) {
		return f, nil, web.FileTooLarge("s3", f.Name, limit)
	}
	if err != nil {
		return f, nil, fmt.Errorf("s3: reading the file: %w", err)
	}
	f.Size = int64(len(b))
	return f, b, nil
}

func (a *Adapter) Write(ctx context.Context, conn connectors.Connection, folder, name, mimeType string, content []byte) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	p, err := s.folder(folder)
	if err != nil {
		return connectors.File{}, err
	}
	if p, err = s.parse(p.id() + name); err != nil {
		return connectors.File{}, err
	}
	h := http.Header{}
	h.Set("Content-Type", mimeType)
	resp, err := a.send(ctx, s, http.MethodPut, s.url(p, nil), content, h, func(status int, b []byte) error {
		return fmt.Errorf("s3: writing the file: %w", s.apiError(status, b))
	})
	if err != nil {
		return connectors.File{}, err
	}
	_ = resp.Body.Close()
	// S3 does not answer a write with its time, which a watch needs to
	// know the agent's own writes. Without it, a watch may see this one.
	modified := a.now()
	if t, err := a.modified(ctx, s, p); err == nil {
		modified = t
	}
	return fileOf(p.bucket, p.key, int64(len(content)), modified, mimeType), nil
}

func (a *Adapter) Bin() string {
	return "for good: S3 has no bin, unless the bucket keeps versions"
}

// Move copies the object to its new key and deletes the old one: S3
// cannot rename. A folder is only a prefix of many keys, so it cannot be
// moved here.
func (a *Adapter) Move(ctx context.Context, conn connectors.Connection, id, folder, name string) (connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return connectors.File{}, err
	}
	from, err := s.parse(id)
	if err != nil {
		return connectors.File{}, err
	}
	if from.key == "" || strings.HasSuffix(from.key, "/") {
		return connectors.File{}, errors.New("s3 cannot move a folder, only the files in it")
	}
	// Empty is the folder the file is in.
	if folder == "" {
		folder = from.bucket + "/" + strings.TrimSuffix(from.key, path.Base(from.key))
	}
	dir, err := s.folder(folder)
	if err != nil {
		return connectors.File{}, err
	}
	to, err := s.parse(dir.id() + cmp.Or(name, path.Base(from.key)))
	if err != nil {
		return connectors.File{}, err
	}
	if to == from {
		return connectors.File{}, errors.New("the file is there already")
	}
	h := http.Header{}
	h.Set("X-Amz-Copy-Source", sigv4.URIEncode("/"+from.bucket+"/"+from.key, true))
	resp, err := a.send(ctx, s, http.MethodPut, s.url(to, nil), nil, h, func(status int, b []byte) error {
		return fmt.Errorf("s3: copying the file: %w", s.apiError(status, b))
	})
	if err != nil {
		return connectors.File{}, err
	}
	_ = resp.Body.Close()
	if err := a.Delete(ctx, conn, id); err != nil {
		return connectors.File{}, fmt.Errorf("the file was copied to %s, but %w", to.id(), err)
	}
	modified := a.now()
	if t, err := a.modified(ctx, s, to); err == nil {
		modified = t
	}
	return fileOf(to.bucket, to.key, 0, modified, ""), nil
}

func (a *Adapter) Delete(ctx context.Context, conn connectors.Connection, id string) error {
	s, err := settingsOf(conn)
	if err != nil {
		return err
	}
	p, err := s.parse(id)
	if err != nil {
		return err
	}
	if p.key == "" || strings.HasSuffix(p.key, "/") {
		return errors.New("s3 cannot delete a folder, only the files in it")
	}
	resp, err := a.send(ctx, s, http.MethodDelete, s.url(p, nil), nil, nil, func(status int, b []byte) error {
		return fmt.Errorf("s3: deleting the file: %w", s.apiError(status, b))
	})
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

// MakeFolder puts an empty object named as the folder, which is how S3's
// consoles show a folder that holds nothing yet.
func (a *Adapter) MakeFolder(ctx context.Context, conn connectors.Connection, folder, name string) (connectors.File, error) {
	f, err := a.Write(ctx, conn, folder, name+"/", "application/x-directory", nil)
	if err != nil {
		return f, err
	}
	return connectors.File{ID: f.ID, Name: name, Folder: true, Modified: f.Modified}, nil
}

// modified asks S3 when the object at p last changed.
func (a *Adapter) modified(ctx context.Context, s settings, p place) (time.Time, error) {
	resp, err := a.send(ctx, s, http.MethodHead, s.url(p, nil), nil, nil, s.apiError)
	if err != nil {
		return time.Time{}, err
	}
	_ = resp.Body.Close()
	return http.ParseTime(resp.Header.Get("Last-Modified"))
}

// Changes lists the folder and returns its files changed since the cursor,
// oldest first. The cursor is two Unix times: the newest change when the
// watch started, before which nothing is new, and the newest change seen
// since. Only S3's own times are compared, so the clocks of the control
// plane and the store need not agree.
func (a *Adapter) Changes(ctx context.Context, conn connectors.Connection, folder, cursor string) ([]connectors.File, string, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return nil, "", err
	}
	p, err := s.folder(folder)
	if err != nil {
		return nil, "", err
	}
	// Keys are listed by name, not by time, so past the bound a new file
	// could be missed without a word.
	files, more, err := a.list(ctx, s, p, maxWatchPages)
	if err != nil {
		return nil, "", err
	}
	if more {
		return nil, "", fmt.Errorf("s3: the folder holds more than %d files, more than a watch can read; move the files done with out of it", maxWatchPages*1000)
	}
	files = slices.DeleteFunc(files, func(f connectors.File) bool { return f.Folder })
	var newest int64
	for _, f := range files {
		newest = max(newest, f.Modified.Unix())
	}
	start, seen, ok := parseCursor(cursor)
	if !ok {
		// A new watch, or a cursor of another kind: start from now.
		return nil, formatCursor(newest, newest), nil
	}
	since := seen - int64(overlap/time.Second)
	files = slices.DeleteFunc(files, func(f connectors.File) bool {
		t := f.Modified.Unix()
		return t <= start || t < since
	})
	slices.SortStableFunc(files, func(x, y connectors.File) int { return x.Modified.Compare(y.Modified) })
	return files, formatCursor(start, max(seen, newest)), nil
}

func formatCursor(start, seen int64) string {
	return strconv.FormatInt(start, 10) + ":" + strconv.FormatInt(seen, 10)
}

func parseCursor(c string) (start, seen int64, ok bool) {
	a, b, found := strings.Cut(c, ":")
	start, err1 := strconv.ParseInt(a, 10, 64)
	seen, err2 := strconv.ParseInt(b, 10, 64)
	return start, seen, found && err1 == nil && err2 == nil
}

// searchKeep bounds what Search returns.
const searchKeep = 25

// Search finds files in folder, and in the folders inside it, whose names
// hold every word of query. S3 cannot look inside files.
func (a *Adapter) Search(ctx context.Context, conn connectors.Connection, folder, query string) ([]connectors.File, error) {
	s, err := settingsOf(conn)
	if err != nil {
		return nil, err
	}
	p, err := s.folder(folder)
	if err != nil {
		return nil, err
	}
	words := strings.Fields(strings.ToLower(query))
	q := url.Values{"list-type": {"2"}}
	if p.key != "" {
		q.Set("prefix", p.key)
	}
	var out []connectors.File
	for range maxPages {
		var r struct {
			Contents []struct {
				Key      string    `xml:"Key"`
				Size     int64     `xml:"Size"`
				Modified time.Time `xml:"LastModified"`
			} `xml:"Contents"`
			Truncated bool   `xml:"IsTruncated"`
			Next      string `xml:"NextContinuationToken"`
		}
		if err := a.getXML(ctx, s, s.url(place{bucket: p.bucket}, q), &r); err != nil {
			return nil, fmt.Errorf("s3: searching the folder: %w", err)
		}
		for _, c := range r.Contents {
			name := strings.ToLower(path.Base(c.Key))
			if strings.HasSuffix(c.Key, "/") || len(words) == 0 {
				continue
			}
			if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(name, w) }) {
				out = append(out, fileOf(p.bucket, c.Key, c.Size, c.Modified, ""))
			}
		}
		if !r.Truncated || r.Next == "" {
			break
		}
		q.Set("continuation-token", r.Next)
	}
	// The newest first: what was just added is most often what is wanted.
	slices.SortFunc(out, func(x, y connectors.File) int { return y.Modified.Compare(x.Modified) })
	return out[:min(len(out), searchKeep)], nil
}
