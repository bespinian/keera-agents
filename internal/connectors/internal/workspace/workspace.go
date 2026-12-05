// Package workspace holds what the Google Workspace API adapters share: the
// service account settings, signing in, as the service account or as each
// person, calling an API as JSON, and finding, checking and creating Docs,
// Sheets and Slides files through Drive.
package workspace

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bespinian/keera-agents/internal/connectors"
	"github.com/bespinian/keera-agents/internal/connectors/internal/apitool"
	"github.com/bespinian/keera-agents/internal/connectors/internal/google"
	"github.com/bespinian/keera-agents/internal/connectors/internal/oauth"
	"github.com/bespinian/keera-agents/internal/connectors/internal/web"
)

// The scopes every file kind adds to its own API's: reading Drive's file
// list to find files, and making files in a folder, which only Drive can do.
// drive.file reaches only files the connector created or was shared.
const (
	scopeDriveMetadata = "https://www.googleapis.com/auth/drive.metadata.readonly"
	scopeDriveFile     = "https://www.googleapis.com/auth/drive.file"
)

// maxBody bounds an API answer. A large presentation is a few MiB of JSON.
const maxBody = 32 << 20

// Fields are the settings of every Google Workspace kind. api names the API
// to enable, such as "Google Docs API".
func Fields(api string) []connectors.Field {
	return []connectors.Field{
		{
			Name: "service_account_json", Label: "Service account key", Secret: true, Required: true, Multiline: true,
			Help: "The JSON key file of a service account in a project with the " + api + " enabled.",
		},
		{
			Name: "subject", Label: "Act as user",
			Help: "An email in your domain to act as, through domain-wide delegation. " +
				"Leave empty to act as the service account, and share with it what agents may use.",
		},
	}
}

// Settings are what a call is made with, and, for a connector people sign
// in to, who the person is.
type Settings struct {
	google.Creds
	Account string
}

func SettingsOf(conn connectors.Connection) (Settings, error) {
	c, err := google.CredsOf(conn)
	return Settings{Creds: c, Account: conn.Account}, err
}

// Me is a binding to the person the task is for, on a connector people sign
// in to.
const Me = "me"

// Person is how a call reaches the person a binding names: as them, through
// domain-wide delegation, or with their own token for Me. what is theirs
// that a sign-in reaches, such as "mailbox".
func Person(conn connectors.Connection, target, what string) (Settings, error) {
	who := strings.ToLower(strings.TrimSpace(target))
	switch {
	case who == Me && !conn.PerUser:
		return Settings{}, errors.New("me is for a connector people sign in to; name the person's email")
	case who == Me:
		return SettingsOf(conn)
	case conn.PerUser:
		return Settings{}, fmt.Errorf("a person's sign-in reaches only their own %s; name me", what)
	}
	if addr, err := mail.ParseAddress(who); err != nil || addr.Address != who || addr.Name != "" {
		return Settings{}, fmt.Errorf("%q is not an email", web.Short(target, 80))
	}
	s, err := SettingsOf(conn)
	s.Subject = who
	return s, err
}

// PersonTarget checks a binding to a person: probe makes one call as them.
// It returns the target to keep: their email, or Me.
func (c *Client) PersonTarget(ctx context.Context, conn connectors.Connection, target, what string,
	probe func(context.Context, Settings) error,
) (string, error) {
	s, err := Person(conn, target, what)
	if err != nil {
		return "", err
	}
	err = probe(ctx, s)
	// Google refuses to sign in as someone the service account may not act
	// as.
	if _, ok := errors.AsType[*oauth.Error](err); ok && s.Subject != "" {
		return "", google.Delegation(err, c.scope)
	}
	if err != nil {
		return "", err
	}
	if s.Subject == "" {
		return Me, nil
	}
	return s.Subject, nil
}

// PersonRun opens the binding's person for a tool. what is theirs that the
// tool reaches, such as "mailbox".
func PersonRun[T any](what string, f func(ctx context.Context, s Settings, in T) (any, error)) apitool.Run {
	return apitool.Typed(func(ctx context.Context, conn connectors.Connection, target string, in T) (any, error) {
		s, err := Person(conn, target, what)
		if err != nil {
			return nil, err
		}
		return f(ctx, s, in)
	})
}

// ParseTime reads a time the model gives: RFC 3339, or a date.
func ParseTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("%q is not a time; write RFC 3339, such as 2026-11-04T09:00:00+01:00", web.Short(s, 60))
}

// Who says whose access a call has, for errors that ask to share something.
func (s Settings) Who() string {
	if s.Token != "" {
		return cmp.Or(s.Account, "the person the agent works for")
	}
	if s.Subject != "" {
		return s.Subject
	}
	if sa, err := oauth.ParseServiceAccount(s.Key); err == nil {
		return "the service account " + sa.Email
	}
	return "the service account"
}

// Client calls Google APIs with one set of scopes.
type Client struct {
	auth  *google.Auth
	scope string
	drive string
}

// NewClient signs in for scopes. Drive is at the "drive" endpoint, by
// default https://www.googleapis.com.
func NewClient(opts connectors.Options, scopes ...string) *Client {
	return &Client{
		auth:  google.NewAuth(opts),
		scope: strings.Join(scopes, " "),
		drive: web.Endpoint(opts, "drive", "https://www.googleapis.com"),
	}
}

// Do sends in as JSON, unless it is nil, and decodes the answer into out,
// unless it is nil.
func (c *Client) Do(ctx context.Context, s Settings, method, u string, in, out any) error {
	return c.auth.Call(ctx, s.Creds, c.scope, method, u, in, maxBody, out)
}

// Check signs in and makes one cheap call, probe, to prove the key works and
// the API is enabled.
func (c *Client) Check(ctx context.Context, conn connectors.Connection, api string, probe func(context.Context, Settings) error) error {
	s, err := SettingsOf(conn)
	if err != nil {
		return err
	}
	if err := c.auth.Check(ctx, s.Creds, c.scope); err != nil {
		return err
	}
	return SignedIn(probe(ctx, s), api)
}

// SignedIn explains err from the first call after signing in worked. A
// refusal there most often means the API is not enabled.
func SignedIn(err error, api string) error {
	switch web.Status(err) {
	case 0:
		return err
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("signed in, but %w; check that the %s is enabled in the service account's project", err, api)
	}
	return fmt.Errorf("signed in, but %w", err)
}

// Accounts lets people sign in to a kind's connectors with their own
// accounts. An adapter embeds it to implement connectors.PerUser.
type Accounts = oauth.Accounts

// NewAccounts signs people in for client's scopes. apis names the APIs to
// enable, as in Setup.
func NewAccounts(client *Client, apis string) Accounts {
	return client.auth.Accounts(client.scope, apis)
}

// File is a Docs, Sheets or Slides file, as tools return it.
type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	URL      string    `json:"url,omitempty"`
	Modified time.Time `json:"modified,omitzero"`
}

type driveFile struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	MimeType     string    `json:"mimeType"`
	ModifiedTime time.Time `json:"modifiedTime"`
	WebViewLink  string    `json:"webViewLink"`
	Trashed      bool      `json:"trashed"`
}

func (f driveFile) file() File {
	return File{ID: f.ID, Name: f.Name, URL: f.WebViewLink, Modified: f.ModifiedTime}
}

const fileFields = "id,name,mimeType,modifiedTime,webViewLink,trashed"

// ValidID is Google's id alphabet. Ids go into URLs and Drive queries.
var ValidID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)

// parseID reads a file's id, or a URL to it as people paste it, such as
// https://docs.google.com/document/d/<id>/edit, or a folder's.
func parseID(s string) (string, error) {
	id := strings.TrimSpace(s)
	if strings.Contains(id, "://") {
		if u, err := url.Parse(id); err == nil {
			id = u.Query().Get("id")
			parts := strings.Split(u.Path, "/")
			for i, p := range parts {
				if (p == "d" || p == "folders") && i+1 < len(parts) {
					id = parts[i+1]
					break
				}
			}
		}
	}
	if !ValidID.MatchString(id) {
		return "", fmt.Errorf("%q is not a Google file id or link", web.Short(s, 80))
	}
	return id, nil
}

// Files is the Drive side of one file kind: Docs, Sheets or Slides.
type Files struct {
	*Client
	// Label is the product, such as "Google Docs", and Scope its API's.
	Label, Scope string
	// MimeType is the kind's Drive type. Noun names one file, such as
	// "document"; tools take its id as <noun>_id.
	MimeType, Noun string
	// API is where the kind's own API serves its files, such as
	// https://docs.googleapis.com/v1/documents.
	API string
}

// NewFiles gives f a client for its Scope and Drive's.
func NewFiles(opts connectors.Options, f Files) Files {
	f.Client = NewClient(opts, f.Scope, scopeDriveMetadata, scopeDriveFile)
	return f
}

// apis names the APIs to enable.
func (f Files) apis() string { return f.Label + " API and the Google Drive API" }

// NewAccounts lets people sign in to the kind's connectors.
func (f Files) NewAccounts() Accounts { return NewAccounts(f.Client, f.apis()) }

// IDParam is the schema of the tool argument that names a file.
func (f Files) IDParam() string {
	return `"` + f.Noun + `_id":{"type":"string","description":"The ` + f.Noun +
		`'s id or link. Optional when the connector is bound to one ` + f.Noun + `."}`
}

// Describe is the kind's descriptor, with what sets it apart: its kind and
// summary.
func (f Files) Describe(kind connectors.Kind, summary string) connectors.Descriptor {
	plural := f.Noun + "s"
	return connectors.Descriptor{
		Kind:     kind,
		Label:    f.Label,
		Vendor:   "Google",
		Category: "Documents",
		Summary:  summary,
		Fields:   Fields(f.Label + " API"),
		Setup: Setup(f.apis(),
			"the "+plural+", or a folder holding them, as Editor for agents that write,",
			"A service account has no storage of its own, so agents can then change "+plural+" but not create new ones.",
			f.Scope, scopeDriveMetadata, scopeDriveFile),
		TargetLabel: strings.ToUpper(f.Noun[:1]) + f.Noun[1:],
		TargetHelp:  "A " + f.Noun + "'s link or ID, or * for every " + f.Noun + " the connector can see.",
		AnyTarget:   true,
	}
}

// Open reads a tool's settings and the file it works on, as pick chooses.
func (f Files) Open(conn connectors.Connection, target, id string) (Settings, string, error) {
	s, err := SettingsOf(conn)
	if err != nil {
		return s, "", err
	}
	id, err = f.pick(target, id)
	return s, id, err
}

// BatchUpdate changes a Docs or Slides file with requests, in one go.
func (f Files) BatchUpdate(ctx context.Context, s Settings, id string, requests ...any) error {
	return f.batch(ctx, s, id, nil, requests...)
}

func (f Files) batch(ctx context.Context, s Settings, id string, out any, requests ...any) error {
	return f.Do(ctx, s, http.MethodPost, f.API+"/"+id+":batchUpdate", map[string]any{"requests": requests}, out)
}

// ReplaceAll replaces every find with replace in a Docs or Slides file, on
// only pages when it names some, and says how many it changed. Case matters
// unless matchCase says otherwise.
func (f Files) ReplaceAll(ctx context.Context, s Settings, id, find, replace string, matchCase *bool, pages []string) (int, error) {
	req := map[string]any{
		"containsText": map[string]any{"text": find, "matchCase": matchCase == nil || *matchCase},
		"replaceText":  replace,
	}
	if len(pages) > 0 {
		req["pageObjectIds"] = pages
	}
	var r struct {
		Replies []struct {
			ReplaceAllText struct {
				OccurrencesChanged int `json:"occurrencesChanged"`
			} `json:"replaceAllText"`
		} `json:"replies"`
	}
	if err := f.batch(ctx, s, id, &r, map[string]any{"replaceAllText": req}); err != nil {
		return 0, fmt.Errorf("replacing the text: %w", err)
	}
	if len(r.Replies) == 0 {
		return 0, nil
	}
	return r.Replies[0].ReplaceAllText.OccurrencesChanged, nil
}

// Get reads a file's details and checks it is of the kind.
func (f Files) Get(ctx context.Context, s Settings, id string) (File, error) {
	var d driveFile
	err := f.Do(ctx, s, http.MethodGet, web.WithQuery(f.drive+"/drive/v3/files/"+id, url.Values{
		"fields": {fileFields}, "supportsAllDrives": {"true"},
	}), nil, &d)
	switch {
	case web.Status(err) == http.StatusNotFound:
		return File{}, fmt.Errorf("there is no %s %s, or it is not shared with %s", f.Noun, id, s.Who())
	case err != nil:
		return File{}, err
	case d.Trashed:
		return File{}, fmt.Errorf("%q is in the trash", d.Name)
	case d.MimeType != f.MimeType:
		return File{}, fmt.Errorf("%q is not a Google %s (it is %s)", d.Name, f.Noun, d.MimeType)
	}
	return d.file(), nil
}

// Check proves the key works by asking Drive who the connector is.
func (f Files) Check(ctx context.Context, conn connectors.Connection) error {
	return f.Client.Check(ctx, conn, "Google Drive API", func(ctx context.Context, s Settings) error {
		return f.Do(ctx, s, http.MethodGet, f.drive+"/drive/v3/about?fields=user", nil, &struct{}{})
	})
}

// Target checks a binding's target: AnyTarget, or one file's id or link,
// which it returns as the bare id.
func (f Files) Target(ctx context.Context, conn connectors.Connection, target string) (string, error) {
	if strings.TrimSpace(target) == connectors.AnyTarget {
		return connectors.AnyTarget, nil
	}
	s, err := SettingsOf(conn)
	if err != nil {
		return "", err
	}
	id, err := parseID(target)
	if err != nil {
		return "", err
	}
	if _, err := f.Get(ctx, s, id); err != nil {
		return "", err
	}
	return id, nil
}

// pick returns the file a tool works on: id, which must be target unless
// that is AnyTarget. An empty id is target itself.
func (f Files) pick(target, id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		if target == connectors.AnyTarget {
			return "", apitool.Need(f.Noun+"_id", id)
		}
		return target, nil
	}
	id, err := parseID(id)
	if err != nil {
		return "", err
	}
	if target != connectors.AnyTarget && id != target {
		return "", fmt.Errorf("this connector reaches only the %s %s, not %s", f.Noun, target, id)
	}
	return id, nil
}

// find lists the files of the kind whose name contains name, newest first.
// With a target of one file, it is that file alone.
func (f Files) find(ctx context.Context, s Settings, target, name string, limit int) ([]File, error) {
	if target != connectors.AnyTarget {
		file, err := f.Get(ctx, s, target)
		if err != nil {
			return nil, err
		}
		return []File{file}, nil
	}
	query := fmt.Sprintf("mimeType = '%s' and trashed = false", f.MimeType)
	if name = strings.TrimSpace(name); name != "" {
		query += fmt.Sprintf(" and name contains '%s'", Quote(name))
	}
	q := url.Values{
		"q":                         {query},
		"corpora":                   {"allDrives"},
		"supportsAllDrives":         {"true"},
		"includeItemsFromAllDrives": {"true"},
		"orderBy":                   {"modifiedTime desc"},
		"pageSize":                  {strconv.Itoa(limit)},
		"fields":                    {"files(" + fileFields + ")"},
	}
	var r struct {
		Files []driveFile `json:"files"`
	}
	if err := f.Do(ctx, s, http.MethodGet, web.WithQuery(f.drive+"/drive/v3/files", q), nil, &r); err != nil {
		return nil, err
	}
	out := []File{}
	for _, d := range r.Files {
		out = append(out, d.file())
	}
	return out, nil
}

// FindTool is the find tool every file kind has.
func (f Files) FindTool() apitool.Tool {
	plural := f.Noun + "s"
	return apitool.Tool{
		Name: "find",
		Description: "Find Google " + plural + " by a part of their name, newest first. " +
			"A connector bound to one " + f.Noun + " always returns that one.",
		Parameters: apitool.Schema(`{"type":"object","properties":{
			"name":{"type":"string","description":"Text the name contains. Empty lists the newest."},
			"limit":{"type":"integer","description":"At most this many, 25 by default, up to 100."}}}`),
		Run: apitool.Typed(func(ctx context.Context, conn connectors.Connection, target string, in struct {
			Name  string `json:"name"`
			Limit int    `json:"limit"`
		},
		) (any, error) {
			s, err := SettingsOf(conn)
			if err != nil {
				return nil, err
			}
			files, err := f.find(ctx, s, target, in.Name, apitool.Limit(in.Limit, 25, 100))
			if err != nil {
				return nil, fmt.Errorf("finding %s: %w", plural, err)
			}
			return files, nil
		}),
	}
}

// Create makes an empty file of the kind called name, in folder if it is not
// empty. A service account has no storage of its own, so without a folder
// it works only when acting as a user.
func (f Files) Create(ctx context.Context, s Settings, target, name, folder string) (File, error) {
	if target != connectors.AnyTarget {
		return File{}, fmt.Errorf("this connector reaches only the %s %s, so it cannot create others", f.Noun, target)
	}
	if err := apitool.Need("title", name); err != nil {
		return File{}, err
	}
	meta := map[string]any{"name": strings.TrimSpace(name), "mimeType": f.MimeType}
	if strings.TrimSpace(folder) != "" {
		id, err := parseID(folder)
		if err != nil {
			return File{}, err
		}
		meta["parents"] = []string{id}
	}
	var d driveFile
	err := f.Do(ctx, s, http.MethodPost, web.WithQuery(f.drive+"/drive/v3/files", url.Values{
		"fields": {fileFields}, "supportsAllDrives": {"true"},
	}), meta, &d)
	switch {
	case err != nil && strings.Contains(err.Error(), "storageQuotaExceeded"):
		return File{}, fmt.Errorf("a service account has no Drive storage, so it cannot create a %s; "+
			"the connector must act as a user (%w)", f.Noun, err)
	case err != nil && folder != "" && web.Status(err) == http.StatusNotFound:
		// drive.file reaches only what the connector made or was shared.
		return File{}, fmt.Errorf("the folder was not found, or the connector may not add to it: "+
			"it adds only to folders it created; leave the folder out for My Drive (%w)", err)
	case err != nil:
		return File{}, fmt.Errorf("creating the %s: %w", f.Noun, err)
	}
	return d.file(), nil
}

// Quote escapes a string for a Drive query.
func Quote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s)
}

// Setup is the steps on Google's side for a kind that calls apis with
// scopes. share says what to share with the service account, and note what
// agents then cannot do, if anything.
func Setup(apis, share, note string, scopes ...string) string {
	return "1. In a Google Cloud project, enable the " + apis + " in the " + apiLibrary + ".\n" +
		"2. " + serviceAccount + "\n" +
		"3. Give it access in one of two ways:\n" +
		"   - Share " + share + " with the service account's email. " + note + "\n" +
		"   - Or, as a Workspace administrator, " + delegation(scopes...) + " Then enter the user to act as under Act as user."
}

// DelegationFields are the settings of a kind that always acts as a person,
// through domain-wide delegation. api names the API to enable.
func DelegationFields(api string) []connectors.Field {
	return []connectors.Field{{
		Name: "service_account_json", Label: "Service account key", Secret: true, Required: true, Multiline: true,
		Help: "The JSON key file of a service account with domain-wide delegation, in a project with the " + api + " enabled.",
	}}
}

// DelegationSetup is the steps on Google's side for a kind that always acts
// as a person. reach says what the service account may then do, and steps
// follow as the kind's own.
func DelegationSetup(api, scope, reach string, steps ...string) string {
	lines := []string{
		"In a Google Cloud project, enable the " + api + " in the " + apiLibrary + ".",
		serviceAccount,
		"As a Workspace administrator, " + delegation(scope) + " It may then " + reach + ", so keep its key here only.",
	}
	lines = append(lines, steps...)
	for i, l := range lines {
		lines[i] = strconv.Itoa(i+1) + ". " + l
	}
	return strings.Join(lines, "\n")
}

// delegation is how an administrator lets the service account act as
// people. The scopes are one comma-separated line, as the Admin console
// takes them.
func delegation(scopes ...string) string {
	word := "scope"
	if len(scopes) > 1 {
		word = "scopes"
	}
	return "in the Admin console's [domain-wide delegation](https://admin.google.com/ac/owl/domainwidedelegation), " +
		"add the service account's client ID with the " + word + " `" + strings.Join(scopes, ",") + "`."
}

const (
	apiLibrary = "[API library](https://console.cloud.google.com/apis/library)"
	// serviceAccount is the step that makes the key. Organisations made
	// since May 2024 forbid keys until an administrator allows them.
	serviceAccount = "Create a [service account](https://console.cloud.google.com/iam-admin/serviceaccounts) with a JSON key. " +
		"If your organisation forbids keys, an administrator turns off the policy " +
		"`iam.disableServiceAccountKeyCreation` for the project."
)
