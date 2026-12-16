// Package connectors connects agents to the places a business works in: chat
// services (Microsoft Teams, Google Chat, Slack), file stores (Google Drive,
// OneDrive and SharePoint, S3 buckets), code hosts (GitHub, GitLab), and the
// business's other services, which agents call through typed tools (Jira,
// Salesforce, LinkedIn, AWS, web search and more).
//
// A Connection is one organisation's credentials for one service, such as
// its Slack app. Each kind has an adapter in a package of its own, which
// package all registers here. The control plane reaches it through the interfaces
// it implements, such as Chat, Files, Code, API and PerUser.
package connectors

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Kind string

const (
	Slack       Kind = "slack"
	Teams       Kind = "teams"
	GoogleChat  Kind = "googlechat"
	OpenWebUI   Kind = "openwebui"
	GoogleDrive Kind = "gdrive"
	OneDrive    Kind = "onedrive"
	S3          Kind = "s3"
	GitHub      Kind = "github"
	GitLab      Kind = "gitlab"

	Jira            Kind = "jira"
	Confluence      Kind = "confluence"
	Trello          Kind = "trello"
	GoogleDocs      Kind = "gdocs"
	GoogleSheets    Kind = "gsheets"
	GoogleSlides    Kind = "gslides"
	GoogleCalendar  Kind = "gcalendar"
	GoogleMeet      Kind = "gmeet"
	Gmail           Kind = "gmail"
	Outlook         Kind = "outlook"
	OutlookCalendar Kind = "outlookcalendar"
	HubSpot         Kind = "hubspot"
	Salesforce      Kind = "salesforce"
	Freshdesk       Kind = "freshdesk"
	Postgres        Kind = "postgres"
	Kubernetes      Kind = "kubernetes"
	AWS             Kind = "aws"
	Azure           Kind = "azure"
	GCP             Kind = "gcp"
	Brave           Kind = "brave"
	LinkedIn        Kind = "linkedin"
	LinkedInPages   Kind = "linkedinpages"
)

// AnyTarget is a binding to everything a connection reaches: every
// conversation a chat bot is in, or every project an API connector sees.
const AnyTarget = "*"

// Connection is one organisation's credentials for one service. Secrets are
// decrypted only to make a call, and never sent to the panel or an agent.
type Connection struct {
	ID      string
	Kind    Kind
	Config  map[string]string
	Secrets map[string]string
	// PerUser is a connection each person signs in to with their own
	// account. Its secrets are then only the OAuth client's. A call made for
	// someone carries their access Token, and Account, who they are at the
	// service; without one, as when the connector is checked, it has
	// neither.
	PerUser bool
	Token   string
	Account string
}

// Who names whose access a call has, for errors: the person it is for, or
// shared on a connection everyone shares.
func (c Connection) Who(shared string) string {
	if !c.PerUser {
		return shared
	}
	return cmp.Or(c.Account, "the person the agent works for")
}

// Field is one setting of a kind, for the panel's form and for checking a
// connection before it is saved.
type Field struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Help     string `json:"help,omitempty"`
	Secret   bool   `json:"secret,omitempty"`
	Required bool   `json:"required,omitempty"`
	// Multiline is for keys and JSON files pasted whole.
	Multiline bool `json:"multiline,omitempty"`
	// Unfolded is an optional setting shown with the required ones, not
	// under Advanced options, as most connections need it.
	Unfolded bool `json:"unfolded,omitempty"`
	// Endpoint is a setting that says where the secrets are sent, or how
	// TLS protects them on the way. Changing it needs the secrets entered
	// again, so whoever edits a connector cannot send its saved token to a
	// server of their own.
	Endpoint bool `json:"endpoint,omitempty"`
}

// Descriptor says what a kind is and what it needs.
type Descriptor struct {
	Kind  Kind   `json:"kind"`
	Label string `json:"label"`
	// Vendor makes the service, such as Google. Category groups kinds in the
	// panel's catalogue, such as Chat or Cloud. Summary says in one sentence
	// what agents do with it.
	Vendor   string `json:"vendor"`
	Category string `json:"category"`
	Summary  string `json:"summary"`
	// Chat kinds take messages and send replies. Files kinds are watched
	// folders and file tools. Code kinds hold repositories agents clone,
	// push to and open changes in. API kinds give agents Tools. Channels
	// kinds are Chat kinds that list their channels for a picker. Inbox
	// kinds are API kinds whose new mail can become tasks. Register sets
	// these, and Tools, from the interfaces the adapter implements.
	Chat     bool    `json:"chat"`
	Channels bool    `json:"channels,omitempty"`
	Files    bool    `json:"files"`
	Code     bool    `json:"code"`
	API      bool    `json:"api"`
	Inbox    bool    `json:"inbox,omitempty"`
	Tools    []Tool  `json:"tools,omitempty"`
	Fields   []Field `json:"fields"`
	// Setup lists, as numbered Markdown steps, what to create on the
	// service's side. It may name {webhook}, which the panel replaces with
	// the address to register.
	Setup string `json:"setup"`
	// TargetLabel and TargetHelp describe what a binding names: a channel,
	// a space, a folder, a Jira project. An API kind without a TargetLabel
	// has nothing to narrow to, and its bindings are AnyTarget.
	TargetLabel string `json:"target_label,omitempty"`
	TargetHelp  string `json:"target_help,omitempty"`
	// AnyTarget is an API kind whose binding may be AnyTarget: everything
	// the connection reaches.
	AnyTarget bool `json:"any_target,omitempty"`
	// Mailbox is an API kind whose binding names a person, such as their
	// mailbox. On a shared connector it acts as that person, so only an
	// administrator may name someone other than themselves.
	Mailbox bool `json:"mailbox,omitempty"`
	// App is a kind whose app calls Keera Agents, such as Open WebUI, where
	// people talk to agents: those connected to it in the mode chat, which
	// they may give work to. The panel shows the address to give the app,
	// which Setup names {url}.
	App bool `json:"app,omitempty"`
	// SignIn is set for a kind whose connectors may let each person sign
	// in with their own account. Register sets it from the PerUser
	// interface.
	SignIn *SignIn `json:"sign_in,omitempty"`
}

// SignIn describes the OAuth client an administrator registers so that
// people can sign in to a service themselves.
type SignIn struct {
	// Fields replace the Descriptor's for a connector people sign in to.
	Fields []Field `json:"fields"`
	// Setup is like the Descriptor's. It may name {callback}, which the
	// panel replaces with the address to register.
	Setup string `json:"setup"`
}

// Person is who sent a message. Email is what maps them to a Keera user, so
// an adapter that cannot find it leaves it empty and the message is refused.
type Person struct {
	Email string
	// ID is who they are at the service, such as a Slack user id. A binding
	// that names it takes their direct messages with the bot.
	ID string
	// Outside is someone from another workspace or tenant, such as a guest
	// in a shared channel. Their email is not trusted, so they are refused.
	Outside bool
}

// Target is where a reply goes.
type Target struct {
	// Conversation is the channel, space or chat. It is what a binding names.
	Conversation string `json:"conversation"`
	// Thread is the thread in it, if any.
	Thread string `json:"thread,omitempty"`
	// Extra is whatever else the service needs to answer, such as Teams'
	// service URL.
	Extra map[string]string `json:"extra,omitempty"`
}

// Inbound is one message for an agent.
type Inbound struct {
	Target Target
	Sender Person
	Text   string
	// MessageID makes a redelivered webhook a no-op.
	MessageID string
	// Direct is a one-to-one chat with the bot. Otherwise the message is in
	// a channel, and the bot was mentioned.
	Direct bool
	// ConversationLabel is the channel's name, for the task's context. A
	// direct message needs none.
	ConversationLabel string
	// Files were sent with the message. They are fetched only once the
	// sender may give the agent work; see ChatFiles.
	Files []Attachment
}

// Attachment is a file sent with a chat message.
type Attachment struct {
	Name     string
	MimeType string
	// Size is zero when the service does not say.
	Size int64
	// Ref is what the adapter fetches the file by, such as its download
	// address. It comes from the verified webhook, never from a model.
	Ref string
	// Skipped says why a file cannot be fetched, such as one shared from
	// Google Drive. The agent is told, so it can tell the person.
	Skipped string
}

// ChatFiles is a chat service whose messages can carry files.
type ChatFiles interface {
	Chat
	// Fetch downloads a file sent with a message, up to limit bytes.
	Fetch(ctx context.Context, conn Connection, f Attachment, limit int64) ([]byte, error)
}

// Said is one earlier message in a thread.
type Said struct {
	// Author is the sender's name, or another bot's, such as an alert's.
	Author string
	Text   string
}

// Threads is a chat service that can read what was said in a thread before
// the bot was asked, so the agent knows what "this" means.
type Threads interface {
	Chat
	// Thread returns the messages in the thread before in, oldest first,
	// since the bot last posted there: its history holds what came before.
	// A message that is not in a thread has none.
	Thread(ctx context.Context, conn Connection, in Inbound) ([]Said, error)
}

// Response is what a webhook answers the service, such as Slack's URL
// verification challenge. A zero Response is 200 with no body.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
}

// Receipt is a verified webhook.
type Receipt struct {
	Messages []Inbound
	Response Response
}

// ErrUnverified is a webhook whose signature or token did not check out. It
// is answered 401 and never processed.
var ErrUnverified = errors.New("connectors: the request is not from the service")

// Adapter is what every kind's adapter does.
type Adapter interface {
	Descriptor() Descriptor
	// Check verifies a connection's settings with the service before it is
	// saved, such as by asking who the bot is.
	Check(ctx context.Context, conn Connection) error
}

// Chat is a chat service.
type Chat interface {
	Adapter
	// Receive verifies and parses one webhook. body is the whole request
	// body, already read, since verification needs the raw bytes.
	Receive(ctx context.Context, conn Connection, r *http.Request, body []byte) (Receipt, error)
	// Send posts text, in Markdown, and returns the new message's id.
	Send(ctx context.Context, conn Connection, to Target, text string) (string, error)
}

// Channel is a conversation a chat bot can post in, for the panel's picker.
type Channel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Private is a channel only its members see. Direct is the direct
	// messages between the bot and one person.
	Private bool `json:"private,omitempty"`
	Direct  bool `json:"direct,omitempty"`
}

// Channels is a chat service that can say where its bot can post, so people
// pick a channel instead of copying its id.
type Channels interface {
	Chat
	// Channels lists the channels the bot is in.
	Channels(ctx context.Context, conn Connection) ([]Channel, error)
	// Direct finds the person with this email and returns their direct
	// messages with the bot, which a binding can name.
	Direct(ctx context.Context, conn Connection, email string) (Channel, error)
}

// File is one file or folder in a file store.
type File struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	MimeType string    `json:"mime_type,omitempty"`
	Size     int64     `json:"size,omitempty"`
	Modified time.Time `json:"modified"`
	WebURL   string    `json:"web_url,omitempty"`
	Folder   bool      `json:"folder,omitempty"`
}

// MaxFileBytes bounds what Write accepts: a simple upload, which every file
// store takes.
const MaxFileBytes = 4 << 20

// MaxReadBytes is the most a caller may ask Read for: what transcription
// models commonly take. Text reads ask for MaxFileBytes.
const MaxReadBytes = 25 << 20

// Files is a file store.
type Files interface {
	Adapter
	// List lists a folder by its id. An empty id is the root the connection
	// can see.
	List(ctx context.Context, conn Connection, folder string) ([]File, error)
	// Read returns a file's content as text where the service can convert
	// it, such as a Google Doc, and as stored otherwise, up to limit bytes.
	Read(ctx context.Context, conn Connection, id string, limit int64) (File, []byte, error)
	// Write creates or replaces the file called name in folder. The caller
	// has checked that name is not empty and has no slashes, that content
	// fits in MaxFileBytes, and has set mimeType.
	Write(ctx context.Context, conn Connection, folder, name, mimeType string, content []byte) (File, error)
	// Changes returns the files added or changed in folder since cursor, and
	// the cursor to ask with next. An empty cursor returns no files, only a
	// cursor to start from, so turning a watch on does not replay the past.
	// A file changed twice may be listed twice, oldest first.
	Changes(ctx context.Context, conn Connection, folder, cursor string) ([]File, string, error)
}

// FileOrganizer is a file store whose files can be moved, renamed and
// deleted, and which makes folders.
type FileOrganizer interface {
	Files
	// Move puts the file id into folder, or leaves it where it is when
	// folder is empty, named name, or as it is named when name is empty.
	// The caller has checked name as Write's.
	Move(ctx context.Context, conn Connection, id, folder, name string) (File, error)
	// Delete puts the file in the store's bin where it has one, so a
	// person can still get it back.
	Delete(ctx context.Context, conn Connection, id string) error
	// MakeFolder makes a folder called name in folder.
	MakeFolder(ctx context.Context, conn Connection, folder, name string) (File, error)
	// Bin says what Delete does with a file, for the tool's description:
	// such as "to the bin, where a person can restore it".
	Bin() string
}

// FolderChecker is a file store that checks a folder when an agent is
// connected to it, so a typo, or a folder not shared, fails then and not
// unnoticed in every watch.
type FolderChecker interface {
	Files
	CheckFolder(ctx context.Context, conn Connection, folder string) error
}

// FileSearcher is a file store that can search, by name and by the words
// in files.
type FileSearcher interface {
	Files
	// Search returns the files and folders in folder, or in folders inside
	// it, that match query, best first. It returns nothing from outside
	// folder.
	Search(ctx context.Context, conn Connection, folder, query string) ([]File, error)
}

// Repo is a repository on a code host.
type Repo struct {
	// Path is owner/name on GitHub, group/project on GitLab.
	Path          string `json:"path"`
	DefaultBranch string `json:"default_branch"`
}

// Issue is an issue, or a pull or merge request when Change is set.
type Issue struct {
	Number   int       `json:"number"`
	Title    string    `json:"title"`
	Body     string    `json:"body,omitempty"`
	State    string    `json:"state"`
	Author   string    `json:"author,omitempty"`
	Labels   []string  `json:"labels,omitempty"`
	WebURL   string    `json:"web_url,omitempty"`
	Change   bool      `json:"change,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Updated  time.Time `json:"updated"`
	Comments []Comment `json:"comments,omitempty"`
}

// Brief is the issue without its body, for lists and for a change the
// agent has just written, so the model's context is not spent on it.
func (i Issue) Brief() Issue {
	i.Body = ""
	return i
}

type Comment struct {
	Author string    `json:"author,omitempty"`
	Body   string    `json:"body"`
	At     time.Time `json:"at"`
	// Path and Line place a comment on a change's code.
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
	// Review is a review's verdict, such as "changes requested".
	Review string `json:"review,omitempty"`
}

// Change asks for a pull request on GitHub, a merge request on GitLab.
type Change struct {
	Branch string
	Base   string
	Title  string
	Body   string
	Draft  bool
}

// Remote is how git reaches a repository: its address, and the user and
// password to send with every request.
type Remote struct {
	URL      string
	User     string
	Password string
}

// Code is a code host.
type Code interface {
	Adapter
	// Repo looks a repository up by its path, to check the connection can
	// reach it and to learn its default branch.
	Repo(ctx context.Context, conn Connection, path string) (Repo, error)
	// Remote returns how git reaches the repository. Its password is the
	// connection's, so it never leaves the control plane.
	Remote(ctx context.Context, conn Connection, path string) (Remote, error)
	// Issues lists issues, or pull or merge requests when changes is set,
	// newest change first. state is open, closed or all.
	Issues(ctx context.Context, conn Connection, path, state string, changes bool) ([]Issue, error)
	// Issue reads one issue, or pull or merge request, with its comments.
	Issue(ctx context.Context, conn Connection, path string, number int, change bool) (Issue, error)
	Comment(ctx context.Context, conn Connection, path string, number int, change bool, body string) error
	// OpenChange opens a pull or merge request.
	OpenChange(ctx context.Context, conn Connection, path string, c Change) (Issue, error)
	// CreateIssue opens an issue.
	CreateIssue(ctx context.Context, conn Connection, path string, e IssueEdit) (Issue, error)
	// EditIssue changes an issue, or a pull or merge request: what e gives.
	EditIssue(ctx context.Context, conn Connection, path string, number int, change bool, e IssueEdit) (Issue, error)
	// Review approves a pull or merge request, asks for changes to it, or
	// comments on it as a review: verdict is approve, request_changes or
	// comment.
	Review(ctx context.Context, conn Connection, path string, number int, verdict, body string) error
	// Checks reports the CI of a branch, or of a pull or merge request when
	// change is not 0.
	Checks(ctx context.Context, conn Connection, path, branch string, change int) (Checks, error)
}

// IssueEdit is what an agent sets on an issue. A nil field, or an empty
// list or state, stays as it is.
type IssueEdit struct {
	Title, Body *string
	// State is open or closed.
	State                   string
	AddLabels, RemoveLabels []string
	// Assignees are usernames, and replace those there are.
	Assignees *[]string
}

// Checks is the CI of one commit: each check or job, and the end of a
// failed one's log, which says what went wrong.
type Checks struct {
	Commit string `json:"commit"`
	// State is success, failure or pending: all of the checks at once.
	State  string  `json:"state"`
	Checks []Check `json:"checks"`
}

type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
	// Log is the end of a failed check's log.
	Log string `json:"log,omitempty"`
}

// Bounds on what Checks reads of failed checks' logs.
const (
	MaxFailedLogs = 3
	MaxLogTail    = 6 << 10
)

// ansi are a terminal's colours and cursor moves, which CI logs are full
// of and which say nothing to a model.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|\r`)

// LogTail is the end of a CI log: its last lines, within MaxLogTail bytes,
// without terminal codes.
func LogTail(log []byte) string {
	s := ansi.ReplaceAllString(strings.ToValidUTF8(string(log), "�"), "")
	if len(s) <= MaxLogTail {
		return s
	}
	s = s[len(s)-MaxLogTail:]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return "[…]\n" + s
}

// Overall is the state of a commit from its checks' states: failure if one
// failed, pending if one is not done, success otherwise.
func Overall(checks []Check) string {
	state := "success"
	for _, c := range checks {
		switch c.State {
		case "failure":
			return "failure"
		case "pending":
			state = "pending"
		}
	}
	if len(checks) == 0 {
		return "none"
	}
	return state
}

// Tool is one thing an API kind lets agents do. Agents see it as
// <kind>_<name>, with a "connector" argument added for the binding's id.
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Parameters is the JSON Schema of the arguments, an object.
	Parameters json.RawMessage `json:"-"`
	// Write changes something in the service. A read-only binding has no
	// such tools.
	Write bool `json:"write,omitempty"`
	// Files names the argument that lists files in the agent's workspace,
	// such as an email's attachments. The tool gets them as []Upload.
	Files string `json:"-"`
}

// Upload is a file from an agent's workspace that a tool call carries.
type Upload struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// officeTypes are the media types of files the standard library may not
// know, as containers often have no mime.types.
var officeTypes = map[string]string{
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".csv":  "text/csv",
	".md":   "text/markdown",
	".txt":  "text/plain",
	".zip":  "application/zip",
}

// UploadType is a file's media type, by its name.
func UploadType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if t, ok := officeTypes[ext]; ok {
		return t
	}
	return cmp.Or(mime.TypeByExtension(ext), "application/octet-stream")
}

// Download is a file a tool fetched, such as an email's attachment. The
// control plane reads it for the agent as files_read reads a file: a PDF as
// its text, an image as a picture. Such a tool's parameters may add
// ReadParams.
type Download struct {
	File    File
	Content []byte
}

// ReadParams are the parameters that say which part of a Download to read,
// as JSON Schema properties to add to a tool's.
const ReadParams = `"pages":{"type":"string","description":"For a PDF: the pages to read, such as 5 or 5-12. Defaults to as many as fit."},
	"slides":{"type":"string","description":"For a PowerPoint presentation: the slides to read, such as 5 or 5-12."},
	"sheet":{"type":"string","description":"For an Excel workbook: the sheet to read, by name."},
	"part":{"type":"integer","description":"For a long file of another kind, or a long sheet: the part to read, from 1."}`

// API is a service agents call through typed tools, such as Jira or AWS.
type API interface {
	Adapter
	Tools() []Tool
	// Target checks a binding's target before it is saved, with the
	// connection, and returns it as it should be stored, such as a Jira
	// project's key in capitals. AnyTarget comes only for a kind that
	// allows it.
	Target(ctx context.Context, conn Connection, target string) (string, error)
	// Call runs one tool. The adapter keeps it within target, unless that
	// is AnyTarget. args are the tool's own arguments; the result is
	// returned to the model as JSON, as it is if it is a string, or read
	// if it is a Download.
	Call(ctx context.Context, conn Connection, target, tool string, args json.RawMessage) (any, error)
}

// Inbox is an API kind whose binding is a mailbox, and whose new mail can
// each become a task.
type Inbox interface {
	API
	// NewMail returns the mail that arrived in the inbox of the binding's
	// mailbox since cursor, oldest first, and the cursor to ask with next.
	// An empty cursor returns no mail, only a cursor to start from, so
	// turning a watch on does not answer the past. It may return only the
	// oldest of many, and the rest next time.
	NewMail(ctx context.Context, conn Connection, target, cursor string) ([]Mail, string, error)
}

// Mail is an email in an inbox.
type Mail struct {
	ID string
	// From is the sender, such as "Ada <ada@example.com>".
	From     string
	Subject  string
	Received time.Time
	// Automatic is mail no person wrote, such as an out-of-office reply or
	// a newsletter. Answering it could start a loop of replies.
	Automatic bool
}

// Grant is what signing someone in gives: a refresh token to get access
// tokens with, the first access token, and who they are at the service.
type Grant struct {
	Refresh string
	Access  string
	Expiry  time.Time
	Account string
}

// PerUser is an adapter whose connectors may let each person sign in with
// their own account, through OAuth with an authorization code and PKCE.
// Each takes a connection with PerUser set and the client in its secrets.
type PerUser interface {
	Adapter
	SignIn() SignIn
	// SignInURL is where the person's browser goes to sign in. redirect is
	// where the service sends them back with a code.
	SignInURL(conn Connection, redirect, state, challenge string) (string, error)
	// Exchange redeems the code they came back with.
	Exchange(ctx context.Context, conn Connection, redirect, code, verifier string) (Grant, error)
	// Refresh gets a new access token. Its Refresh is set only when the
	// service replaced the refresh token.
	Refresh(ctx context.Context, conn Connection, refresh string) (Grant, error)
	// CheckClient checks such a connection in place of Check: nobody has
	// signed in yet, so it proves only that the service knows the client.
	CheckClient(ctx context.Context, conn Connection) error
}

// Options are what every adapter is built with, so tests can point it at a
// fake service.
type Options struct {
	HTTP *http.Client
	// Dial connects as HTTP does, for a service that is not HTTP, such as
	// a database. Nil dials directly, as tests need.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Endpoints overrides a service's base URLs by name, as each adapter
	// documents. Empty uses the real service.
	Endpoints map[string]string
}

var (
	mu       sync.RWMutex
	descs    = map[Kind]Descriptor{}
	adapters = map[Kind]Adapter{}
	// order is the kinds as first registered, which is how the panel
	// lists them.
	order []Kind
)

// Register makes an adapter available. Adapters are created by the server at
// start-up, with its HTTP client.
func Register(a Adapter) {
	d := a.Descriptor()
	_, d.Chat = a.(Chat)
	_, d.Channels = a.(Channels)
	_, d.Files = a.(Files)
	_, d.Code = a.(Code)
	if x, ok := a.(API); ok {
		d.API, d.Tools = true, x.Tools()
	}
	_, d.Inbox = a.(Inbox)
	if p, ok := a.(PerUser); ok {
		signIn := p.SignIn()
		d.SignIn = &signIn
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := descs[d.Kind]; !ok {
		order = append(order, d.Kind)
	}
	adapters[d.Kind] = a
	descs[d.Kind] = d
}

// lookup returns a kind's adapter as T, if it is one.
func lookup[T any](k Kind) (T, bool) {
	mu.RLock()
	defer mu.RUnlock()
	t, ok := adapters[k].(T)
	return t, ok
}

// AdapterFor returns a kind's adapter, whatever it does.
func AdapterFor(k Kind) (Adapter, bool) { return lookup[Adapter](k) }

func ChatFor(k Kind) (Chat, bool) { return lookup[Chat](k) }

func ChannelsFor(k Kind) (Channels, bool) { return lookup[Channels](k) }

func FilesFor(k Kind) (Files, bool) { return lookup[Files](k) }

func FileSearcherFor(k Kind) (FileSearcher, bool) { return lookup[FileSearcher](k) }

func CodeFor(k Kind) (Code, bool) { return lookup[Code](k) }

func APIFor(k Kind) (API, bool) { return lookup[API](k) }

func InboxFor(k Kind) (Inbox, bool) { return lookup[Inbox](k) }

// PerUserFor returns the adapter of a kind people may sign in to.
func PerUserFor(k Kind) (PerUser, bool) { return lookup[PerUser](k) }

// Descriptors lists the registered kinds in the order they were registered.
func Descriptors() []Descriptor {
	mu.RLock()
	defer mu.RUnlock()
	var out []Descriptor
	for _, k := range order {
		out = append(out, descs[k])
	}
	return out
}

// Describe returns one kind's descriptor.
func Describe(k Kind) (Descriptor, bool) {
	mu.RLock()
	defer mu.RUnlock()
	d, ok := descs[k]
	return d, ok
}

// SameServer is a CheckRedirect that follows redirects only on the server
// first asked. A service's address can be a connection's setting, so its
// server could otherwise send the control plane to an internal address.
// Go keeps custom headers such as GitLab's PRIVATE-TOKEN across hosts, too.
func SameServer(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if first := via[0].URL; req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return fmt.Errorf("%s redirected to another server, %s; it was not followed", first.Host, req.URL.Host)
	}
	return nil
}
