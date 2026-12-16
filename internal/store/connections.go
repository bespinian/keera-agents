package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// Connection is one organisation's credentials for one service. Secrets are
// sealed here; the caller opens them with the connection's id. A PerUser
// connection's secrets are only its OAuth client's: each person signs in to
// the service with their own Account.
type Connection struct {
	ID        string            `json:"id"`
	OrgID     string            `json:"org_id"`
	Kind      string            `json:"kind"`
	Name      string            `json:"name"`
	Config    map[string]string `json:"config"`
	Secrets   []byte            `json:"-"`
	PerUser   bool              `json:"per_user"`
	CreatedBy string            `json:"created_by"`
	CreatedAt time.Time         `json:"created_at"`
	UpdatedAt time.Time         `json:"updated_at"`
}

const connectionColumns = `id, org_id, kind, name, config, secrets, per_user, created_by, created_at, updated_at`

func scanConnection(row pgx.Row) (Connection, error) {
	var c Connection
	var cfg []byte
	err := row.Scan(&c.ID, &c.OrgID, &c.Kind, &c.Name, &cfg, &c.Secrets, &c.PerUser, &c.CreatedBy,
		&c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return c, notFound(err)
	}
	_ = json.Unmarshal(cfg, &c.Config)
	if c.Config == nil {
		c.Config = map[string]string{}
	}
	return c, nil
}

func (s *Store) CreateConnection(ctx context.Context, c Connection) (Connection, error) {
	cfg, _ := json.Marshal(c.Config)
	return scanConnection(s.pool.QueryRow(ctx, `INSERT INTO connections
		(id, org_id, kind, name, config, secrets, per_user, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		RETURNING `+connectionColumns, c.ID, c.OrgID, c.Kind, c.Name, cfg, c.Secrets, c.PerUser, c.CreatedBy))
}

// UpdateConnection changes a connection's name, settings and secrets. It
// keeps PerUser: people's sign-ins belong to the kind of connector they
// signed in to.
func (s *Store) UpdateConnection(ctx context.Context, c Connection) (Connection, error) {
	cfg, _ := json.Marshal(c.Config)
	return scanConnection(s.pool.QueryRow(ctx, `UPDATE connections SET name = $2, config = $3,
		secrets = $4, updated_at = now() WHERE id = $1 RETURNING `+connectionColumns,
		c.ID, c.Name, cfg, c.Secrets))
}

func (s *Store) Connection(ctx context.Context, id string) (Connection, error) {
	return scanConnection(s.pool.QueryRow(ctx,
		`SELECT `+connectionColumns+` FROM connections WHERE id = $1`, id))
}

func (s *Store) Connections(ctx context.Context, orgID string) ([]Connection, error) {
	return queryAll(ctx, s, scanConnection, `SELECT `+connectionColumns+` FROM connections
		WHERE org_id = $1 ORDER BY kind, lower(name)`, orgID)
}

func (s *Store) DeleteConnection(ctx context.Context, id string) error {
	return one(s.pool.Exec(ctx, `DELETE FROM connections WHERE id = $1`, id))
}

// Binding modes.
const (
	ModeChat  = "chat"
	ModeWatch = "watch"
	ModeFiles = "files"
	// ModeRepo lets an agent clone a repository, push branches and open
	// pull or merge requests.
	ModeRepo = "repo"
	// ModeRead and ModeWrite let an agent call an API connector's tools:
	// those that only read, or all of them.
	ModeRead  = "read"
	ModeWrite = "write"
	// ModeInbox makes each new email in a mailbox a task, and lets the
	// agent use the connector's tools as ModeWrite does.
	ModeInbox = "inbox"
)

// APIMode reports whether mode uses an API connector's tools.
func APIMode(mode string) bool { return mode == ModeRead || mode == ModeWrite || mode == ModeInbox }

// Writes reports whether mode may use an API connector's tools that change
// things.
func Writes(mode string) bool { return mode == ModeWrite || mode == ModeInbox }

// AnyConversation binds every conversation a chat connection's bot is in.
const AnyConversation = "*"

type Binding struct {
	ID        string `json:"id"`
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	// AgentKind is agent or workspace: a workspace is its owner's alone.
	AgentKind      string `json:"agent_kind"`
	ConnectionID   string `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	Kind           string `json:"kind"`
	Target         string `json:"target"`
	Label          string `json:"label"`
	Mode           string `json:"mode"`
	Prompt         string `json:"prompt"`
	// Tools are the API connector's tools it may use, by name. nil is all.
	Tools       []string   `json:"tools"`
	Cursor      string     `json:"-"`
	CheckedAt   *time.Time `json:"checked_at"`
	CreatedBy   string     `json:"created_by"`
	CreatedByID string     `json:"-"`
	CreatedAt   time.Time  `json:"created_at"`
	// OrgID is the connection's, and AgentOwnerID the agent's, for checks.
	OrgID        string `json:"-"`
	AgentOwnerID string `json:"-"`
}

const bindingSelect = `SELECT b.id, b.agent_id, a.name, b.connection_id, c.name, c.kind, b.target,
	b.label, b.mode, b.prompt, b.tools, b.cursor, b.checked_at, b.created_by, b.created_by_id,
	b.created_at, c.org_id, a.owner_id, a.kind
	FROM bindings b JOIN connections c ON c.id = b.connection_id
	JOIN agents a ON a.id = b.agent_id AND a.deleted_at IS NULL`

func scanBinding(row pgx.Row) (Binding, error) {
	var b Binding
	err := row.Scan(&b.ID, &b.AgentID, &b.AgentName, &b.ConnectionID, &b.ConnectionName, &b.Kind, &b.Target,
		&b.Label, &b.Mode, &b.Prompt, &b.Tools, &b.Cursor, &b.CheckedAt, &b.CreatedBy, &b.CreatedByID,
		&b.CreatedAt, &b.OrgID, &b.AgentOwnerID, &b.AgentKind)
	return b, notFound(err)
}

func (s *Store) queryBindings(ctx context.Context, where string, args ...any) ([]Binding, error) {
	return queryAll(ctx, s, scanBinding, bindingSelect+` WHERE `+where+` ORDER BY b.created_at`, args...)
}

func (s *Store) CreateBinding(ctx context.Context, b Binding) (Binding, error) {
	_, err := s.pool.Exec(ctx, `INSERT INTO bindings (id, agent_id, connection_id, target,
		label, mode, prompt, tools, created_by, created_by_id) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		b.ID, b.AgentID, b.ConnectionID, b.Target, b.Label, b.Mode, b.Prompt, b.Tools, b.CreatedBy,
		b.CreatedByID)
	if err != nil {
		return Binding{}, conflict(err)
	}
	return s.Binding(ctx, b.ID)
}

// UpdateBinding changes where a binding points and what it does. A watch of
// another folder starts afresh, from the folder's changes after now.
func (s *Store) UpdateBinding(ctx context.Context, b Binding) (Binding, error) {
	err := one(s.pool.Exec(ctx, `UPDATE bindings SET
		cursor = CASE WHEN target = $2 THEN cursor ELSE '' END,
		checked_at = CASE WHEN target = $2 THEN checked_at END,
		target = $2, label = $3, mode = $4, prompt = $5, tools = $6
		WHERE id = $1`, b.ID, b.Target, b.Label, b.Mode, b.Prompt, b.Tools))
	if err != nil {
		return Binding{}, err
	}
	return s.Binding(ctx, b.ID)
}

func (s *Store) Binding(ctx context.Context, id string) (Binding, error) {
	return scanBinding(s.pool.QueryRow(ctx, bindingSelect+` WHERE b.id = $1`, id))
}

func (s *Store) AgentBindings(ctx context.Context, agentID string) ([]Binding, error) {
	return s.queryBindings(ctx, `b.agent_id = $1`, agentID)
}

// ConnectionBindings are every agent's and workspace's uses of a connection.
func (s *Store) ConnectionBindings(ctx context.Context, connectionID string) ([]Binding, error) {
	return s.queryBindings(ctx, `b.connection_id = $1`, connectionID)
}

// OrgBindings are the bindings of an organisation's agents and workspaces,
// of the given modes, or of every mode when none is given.
func (s *Store) OrgBindings(ctx context.Context, orgID string, modes []string) ([]Binding, error) {
	return s.queryBindings(ctx, `a.org_id = $1 AND (coalesce(cardinality($2::text[]), 0) = 0 OR b.mode = ANY($2))`,
		orgID, modes)
}

// ChatBindings are the agents listening on a connection.
func (s *Store) ChatBindings(ctx context.Context, connectionID string) ([]Binding, error) {
	return s.queryBindings(ctx, `b.connection_id = $1 AND b.mode = 'chat' AND a.enabled`, connectionID)
}

// ChatHolders are the agents, enabled or not, that take messages in a
// conversation: those connected to it and those connected to every one.
// Every conversation (*) is held by every agent listening anywhere.
func (s *Store) ChatHolders(ctx context.Context, connectionID, conversation string) ([]Binding, error) {
	return s.queryBindings(ctx, `b.connection_id = $1 AND b.mode = 'chat'
		AND ($2 = '*' OR b.target IN ($2, '*'))`, connectionID, conversation)
}

// Watches are every folder and mailbox watch of enabled agents.
func (s *Store) Watches(ctx context.Context) ([]Binding, error) {
	return s.queryBindings(ctx, `b.mode IN ('watch', 'inbox') AND a.enabled`)
}

func (s *Store) BindingCounts(ctx context.Context, orgID string) (map[string]int, error) {
	return s.countBy(ctx, `SELECT b.connection_id, count(*) FROM bindings b
		JOIN connections c ON c.id = b.connection_id
		JOIN agents a ON a.id = b.agent_id AND a.deleted_at IS NULL
		WHERE c.org_id = $1 GROUP BY b.connection_id`, orgID)
}

// AgentBindingCounts counts each agent's bindings, for the agent list.
func (s *Store) AgentBindingCounts(ctx context.Context, orgID string) (map[string]int, error) {
	return s.countBy(ctx, `SELECT b.agent_id, count(*) FROM bindings b
		JOIN agents a ON a.id = b.agent_id AND a.deleted_at IS NULL
		WHERE a.org_id = $1 GROUP BY b.agent_id`, orgID)
}

// AgentBindingCount counts one agent's bindings, as AgentBindingCounts does.
func (s *Store) AgentBindingCount(ctx context.Context, agentID string) (int, error) {
	return s.bindingCount(ctx, `b.agent_id = $1`, agentID)
}

// ConnectionBindingCount counts one connection's bindings, as BindingCounts
// does.
func (s *Store) ConnectionBindingCount(ctx context.Context, connectionID string) (int, error) {
	return s.bindingCount(ctx, `b.connection_id = $1`, connectionID)
}

// bindingCount counts bindings of machines that are not deleted.
func (s *Store) bindingCount(ctx context.Context, where, arg string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM bindings b
		JOIN agents a ON a.id = b.agent_id AND a.deleted_at IS NULL WHERE `+where, arg).Scan(&n)
	return n, err
}

// SetWatchCursor notes where a watch of folder, or of a mailbox, has read
// to. A watch moved elsewhere since keeps its fresh start.
func (s *Store) SetWatchCursor(ctx context.Context, id, folder, cursor string) error {
	_, err := s.pool.Exec(ctx, `UPDATE bindings SET cursor = $3, checked_at = now()
		WHERE id = $1 AND target = $2`, id, folder, cursor)
	return err
}

// RecordWrite notes a file an agent wrote through a connection, with the
// time the service gave it, so the agent's watches can skip the change.
func (s *Store) RecordWrite(ctx context.Context, agentID, connectionID, fileID string, modified time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO written_files (agent_id, connection_id, file_id, modified)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (agent_id, connection_id, file_id)
		DO UPDATE SET modified = excluded.modified, written_at = now()`,
		agentID, connectionID, fileID, modified)
	return err
}

// Wrote reports whether the agent's own write is the file's last change.
func (s *Store) Wrote(ctx context.Context, agentID, connectionID, fileID string, modified time.Time) (bool, error) {
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM written_files
		WHERE agent_id = $1 AND connection_id = $2 AND file_id = $3 AND modified = $4)`,
		agentID, connectionID, fileID, modified).Scan(&ok)
	return ok, err
}

// PruneWrites forgets writes older than before: a watch reads its folder's
// changes every few minutes, so it has long passed them.
func (s *Store) PruneWrites(ctx context.Context, before time.Time) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM written_files WHERE written_at < $1`, before)
	return err
}

func (s *Store) DeleteBinding(ctx context.Context, id string) error {
	return one(s.pool.Exec(ctx, `DELETE FROM bindings WHERE id = $1`, id))
}
