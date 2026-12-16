// Package protocol is the runtime API between the control plane and the
// agent runtime in each container (`keera-agents-runtime agent`).
//
// The runtime calls the control plane, never the other way round, so a
// container needs no open port. It authenticates every call with its runtime
// token as a bearer token:
//
//	GET  /runtime/v1/bootstrap                who it is, its gateway key, its tools
//	GET  /runtime/v1/tasks/next?wait=30s      the next task, or 204 after the wait
//	POST /runtime/v1/tasks/{id}/events        what it did, as it goes
//	POST /runtime/v1/tasks/{id}/finish        how the task ended
//	POST /runtime/v1/tasks/{id}/tools/{name}  a platform tool, run by the control plane
//	GET  /runtime/v1/skills/{name}            one of its skills, whole
//	*    /runtime/v1/git/{binding}/...        git over HTTP to a repository it is bound to
//	POST /runtime/v1/workspace/tools/{name}   a platform tool, for a workspace
//
// A workspace runs `keera-agents-runtime workspace` instead. It takes no tasks, so it
// calls only the bootstrap, the skills, the git proxy and the workspace's
// tools route.
// It is the one container that is called: keera-agents dials its front on
// FrontPort to pass its owner's connections through (see Stream).
//
// Platform tools run in the control plane because they need credentials the
// container must never hold: a chat service's bot token, a Drive service
// account, a GitHub token. The container only holds its runtime token and its
// gateway key. Git goes the same way: the runtime serves GitProxyURL inside
// the container, adds its token, and the control plane adds the host's.
package protocol

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	prefix        = "/runtime/v1"
	BootstrapPath = prefix + "/bootstrap"
	NextTaskPath  = prefix + "/tasks/next"
	// TaskPath is followed by /{id}/events, /{id}/finish or
	// /{id}/tools/{name}. A tool call's body is the tool's arguments.
	TaskPath = prefix + "/tasks"
	// GitPath is followed by /{binding}/ and git's own path, such as
	// /{binding}/web.git/info/refs.
	GitPath = prefix + "/git"
	// WorkspaceToolPath is followed by /{name}. The body is the tool's
	// arguments.
	WorkspaceToolPath = prefix + "/workspace/tools"
	// SkillPath is followed by /{name}, a skill's name.
	SkillPath = prefix + "/skills"

	// MaxWait bounds a long poll for the next task.
	MaxWait = 50 * time.Second
)

// The environment the control plane gives an agent container.
const (
	EnvRuntimeURL   = "KEERA_AGENTS_RUNTIME_URL"
	EnvRuntimeToken = "KEERA_AGENTS_RUNTIME_TOKEN"
	EnvAgentID      = "KEERA_AGENT_ID"
	// EnvWorkspace is the persistent volume: memory, conversations, files.
	EnvWorkspace = "KEERA_AGENT_WORKSPACE"
)

// GitProxyURL is where git in an agent's commands reaches its repositories:
// the runtime listens there, on the loopback only.
const GitProxyURL = "http://127.0.0.1:7417"

// BranchPrefix starts every branch an agent may push. Others, such as main,
// are refused, so its work always reaches a person as a pull request.
const BranchPrefix = "keera/"

// Workspace is where the volume is mounted when EnvWorkspace is unset.
const Workspace = "/workspace"

// FrontPort is where a workspace's runtime takes connections from
// keera-agents. Nothing else in the container listens beyond the loopback.
const FrontPort = 7420

// StreamProtocol is the Upgrade token of a connection passed through to a
// port in a workspace: an HTTP/1.1 request answered 101, then raw bytes
// both ways. The `keera` CLI opens one to keera-agents, which opens one to
// the workspace's front.
const StreamProtocol = "keera-stream"

// The ports a stream may name besides a number: what the workspace's
// experience serves, and its SSH server.
const (
	PortWeb = "web"
	PortSSH = "ssh"
)

// Port checks the port a stream names: web, ssh, or a number from 1 to
// 65535 written plainly, as 3000 and not 03000. It returns the number, or 0
// for a name.
func Port(name string) (int, bool) {
	if name == PortWeb || name == PortSSH {
		return 0, true
	}
	n, err := strconv.Atoi(name)
	if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != name {
		return 0, false
	}
	return n, true
}

// Bootstrap is everything the runtime needs to start. It is fetched again
// when a task's Version differs, every few minutes, and when the gateway
// answers 401, since the key may have been replaced.
type Bootstrap struct {
	// Version changes whenever anything in the bootstrap may have changed:
	// the agent's settings, its key, its tools. Each Task carries the current
	// one, so the runtime fetches the bootstrap again when they differ. It
	// is empty when the bootstrap is missing what the gateway lists.
	Version string      `json:"version"`
	Agent   Agent       `json:"agent"`
	Gateway GatewayInfo `json:"gateway"`
	// Tools are the platform tools this agent may call during a task.
	Tools []ToolSpec `json:"tools"`
	// Connected lists what the agent is connected to, for its prompt: the
	// tools' descriptions alone are easy to miss.
	Connected []Connected `json:"connected,omitempty"`
	// Skills are the skills it was given. The runtime fetches one whole
	// from SkillPath when it needs it.
	Skills []SkillRef `json:"skills,omitempty"`
	// Workspace is set for a workspace only.
	Workspace *WorkspaceInfo `json:"workspace,omitempty"`
}

// What a Connected is.
const (
	ConnectedChannel    = "channel"
	ConnectedFolder     = "folder"
	ConnectedRepository = "repository"
	ConnectedService    = "service"
	ConnectedSquad      = "squad"
)

// Connected is one channel, folder, repository, service or squad an agent
// is connected to.
type Connected struct {
	// ID is what the tools take to name it.
	ID   string `json:"id"`
	What string `json:"what"`
	// Service is the service's name, such as GitHub.
	Service string `json:"service"`
	// Name is what it is called: a repository's owner/name, or a label
	// and the target it stands for.
	Name     string `json:"name"`
	ReadOnly bool   `json:"read_only,omitempty"`
	// Clone is the command that clones a repository.
	Clone string `json:"clone,omitempty"`
}

// WorkspaceInfo is what a workspace's runtime needs beyond an agent's.
type WorkspaceInfo struct {
	// Experience is "terminal" (pi) or "vscode" (code-server).
	Experience string `json:"experience"`
	// SSHKeys are the owner's public keys, as authorized_keys lines.
	SSHKeys []string `json:"ssh_keys"`
	// IngressSecret is what keera-agents presents to the front. It changes
	// at each start.
	IngressSecret string `json:"ingress_secret"`
}

type Agent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Instructions are the agent's own system prompt. The gateway adds the
	// organisation's and project's in front of it.
	Instructions string `json:"instructions"`
	// Model is a gateway alias: a model or a router.
	Model string `json:"model"`
	// Builtins are the runtime's own tools this agent may use: shell, files,
	// memory, web.
	Builtins []string `json:"builtins"`
	// MaxSteps bounds the model calls of one task. Zero means no limit:
	// the task's deadline still stops it.
	MaxSteps int    `json:"max_steps"`
	Owner    Person `json:"owner"`
	// TextOnly says the model reads no images, so the runtime leaves them
	// out. False when the gateway could not be asked.
	TextOnly bool `json:"text_only,omitempty"`
}

// The runtime's builtin tools.
const (
	BuiltinShell  = "shell"
	BuiltinFiles  = "files"
	BuiltinMemory = "memory"
	BuiltinWeb    = "web"
)

// Builtins lists every builtin, in the order the panel shows them.
var Builtins = []string{BuiltinMemory, BuiltinFiles, BuiltinShell, BuiltinWeb}

// SessionHeader carries a task's id on gateway requests, so the gateway
// shows each task as one session.
const SessionHeader = "X-Keera-Session"

type GatewayInfo struct {
	// BaseURL is the inference API, such as http://gateway:8080/api/v1.
	BaseURL string `json:"base_url"`
	// APIKey is the agent's own key. The gateway applies its guardrails,
	// budgets and filters to every request made with it.
	APIKey string `json:"api_key"`
	// MCP are the gateway's MCP servers, as URLs that take the same key.
	MCP []MCPServer `json:"mcp,omitempty"`
}

type MCPServer struct {
	Alias string `json:"alias"`
	URL   string `json:"url"`
}

type Person struct {
	Email string `json:"email,omitempty"`
}

// Task sources.
const (
	SourceChat     = "chat"
	SourceSchedule = "schedule"
	SourceBoard    = "board"
	SourceFile     = "file"
	SourceMail     = "mail"
	SourceManual   = "manual"
)

// Task is one piece of work for the agent.
type Task struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Prompt string `json:"prompt"`
	// Conversation names the thread a chat task belongs to, so the runtime
	// can keep its history. Empty for a task that stands alone.
	Conversation string `json:"conversation,omitempty"`
	RequestedBy  Person `json:"requested_by"`
	// Context says where the task came from in words the model can use,
	// such as the channel, the card or the file.
	Context  string    `json:"context,omitempty"`
	Deadline time.Time `json:"deadline"`
	// Version is the bootstrap's current Version.
	Version     string      `json:"version"`
	Attachments Attachments `json:"attachments,omitzero"`
	// History is the chat so far, for a task from an app that keeps the
	// chat itself and sends all of it with each message, such as Open
	// WebUI. The runtime uses it instead of the history it keeps.
	History []Turn `json:"history,omitempty"`
}

// Turn is one earlier message of a chat: "user" or "assistant", and its text.
type Turn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Limits on a task's history. The oldest turns are dropped first.
const (
	MaxHistoryTurns = 20
	MaxHistoryBytes = 256 << 10
)

// Attachments are what someone attached to a chat message, as Keera Chat
// sends them to a model: images as data URLs, and other files as text. A PDF
// is its pages' images for a model that reads images, and its text for one
// that does not.
type Attachments struct {
	Images []string `json:"images,omitempty"`
	Files  []File   `json:"files,omitempty"`
}

func (a Attachments) Empty() bool { return len(a.Images) == 0 && len(a.Files) == 0 }

type File struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Limits on a message's attachments. Keera Chat has the same.
const (
	MaxImages    = 10
	MaxFiles     = 10
	MaxFileBytes = 512 << 10
	// MaxMessageBytes bounds a chat message with its attachments, as JSON.
	MaxMessageBytes = 32 << 20
)

// imagePrefixes are the image formats every model API accepts.
var imagePrefixes = []string{
	"data:image/png;base64,", "data:image/jpeg;base64,",
	"data:image/gif;base64,", "data:image/webp;base64,",
}

// Check reports what is wrong with the attachments, in words for the
// person, or "" when nothing is.
func (a Attachments) Check() string {
	if len(a.Images) > MaxImages {
		return fmt.Sprintf("attach at most %d images to one message", MaxImages)
	}
	for _, img := range a.Images {
		if !validImage(img) {
			return "images must be PNG, JPEG, GIF or WebP"
		}
	}
	if len(a.Files) > MaxFiles {
		return fmt.Sprintf("attach at most %d files to one message", MaxFiles)
	}
	for _, f := range a.Files {
		if strings.TrimSpace(f.Name) == "" {
			return "every file needs a name"
		}
		if len(f.Text) > MaxFileBytes {
			return fmt.Sprintf("%s is larger than %d KB", f.Name, MaxFileBytes>>10)
		}
	}
	return ""
}

func validImage(url string) bool {
	for _, p := range imagePrefixes {
		if data, ok := strings.CutPrefix(url, p); ok {
			_, err := base64.StdEncoding.DecodeString(data)
			return data != "" && err == nil
		}
	}
	return false
}

// Event kinds.
const (
	EventMessage    = "message"
	EventToolCall   = "tool_call"
	EventToolResult = "tool_result"
	EventLog        = "log"
)

// MaxEventText bounds an event's text and data; the runner cuts longer text
// and drops longer data.
const MaxEventText = 16 << 10

// MaxEvents bounds the events of one report; the runner drops the rest.
const MaxEvents = 200

// Event is one thing the agent did. Text is what the panel shows.
type Event struct {
	Kind string          `json:"kind"`
	Text string          `json:"text"`
	Data json.RawMessage `json:"data,omitempty"`
	At   time.Time       `json:"at"`
}

type Events struct {
	Events []Event `json:"events"`
}

// Finish states.
const (
	Succeeded = "succeeded"
	Failed    = "failed"
)

// Finish ends a task. Result is what goes back to whoever asked: the chat
// thread, the card or the schedule's chat.
type Finish struct {
	State  string `json:"state"`
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
}

// ToolSpec describes a tool in the shape of an OpenAI function.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	// Files names the argument that lists files in the agent's own
	// workspace by their paths, such as an email's attachments. The
	// runtime reads them and sends each in its place, as a FileData: the
	// control plane cannot reach the workspace.
	Files string `json:"files,omitempty"`
}

// FileData is a file from an agent's workspace that a tool call carries.
type FileData struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// Bounds on the files one tool call carries: in all, what Microsoft Graph
// takes in one request, which keeps the call well within its body's limit.
const (
	MaxToolFiles     = 10
	MaxToolFileBytes = 3 << 20
)

// ToolResult is what the model sees.
type ToolResult struct {
	Content string `json:"content"`
	// Images are data URLs, such as a stored picture an agent reads, which
	// a model that reads images sees after the tool's results.
	Images  []string `json:"images,omitempty"`
	IsError bool     `json:"is_error,omitempty"`
}

// MaxImageBytes bounds an image a tool returns. As a data URL, a third
// larger, it stays within every model API's limit.
const MaxImageBytes = 3 << 20

// ImageURL is an image as a data URL, or "" when it is not one every model
// API reads, or larger than MaxImageBytes.
func ImageURL(mime string, data []byte) string {
	if len(data) == 0 || len(data) > MaxImageBytes {
		return ""
	}
	url := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
	if !slices.ContainsFunc(imagePrefixes, func(p string) bool { return strings.HasPrefix(url, p) }) {
		return ""
	}
	return url
}

// ToolImage reports whether url is an image a tool may return: a data URL
// that ImageURL could have made.
func ToolImage(url string) bool {
	return len(url) <= base64.StdEncoding.EncodedLen(MaxImageBytes)+32 && validImage(url)
}

// MaxToolResult bounds a tool's answer, so one answer cannot fill the
// model's context.
const MaxToolResult = 64 << 10

// Cut shortens s to n bytes, ending it with more. It drops a character the
// cut would split, which Postgres and models refuse.
func Cut(s string, n int, more string) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + more
}

// CutResult keeps a tool's result within MaxToolResult and says when it was
// cut, so the model asks for less instead of trusting a partial answer. The
// note fits within the bound too.
func CutResult(s string) string {
	if len(s) <= MaxToolResult {
		return s
	}
	note := fmt.Sprintf("\n[Cut at %d KiB of %d KiB. Ask for less, such as with a narrower query or a smaller limit.]",
		MaxToolResult>>10, len(s)>>10)
	return Cut(s, MaxToolResult-len(note), note)
}
