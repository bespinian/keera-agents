package store

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/bespinian/keera-agents/internal/protocol"
)

// Task states.
const (
	TaskQueued    = "queued"
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

// Origin is where a task came from and where its result goes. Only the
// fields of its source are set.
type Origin struct {
	// Label is what the panel shows, such as "Slack #sales".
	Label string `json:"label,omitempty"`
	// A chat message: the connection and the place to reply.
	ConnectionID string            `json:"connection_id,omitempty"`
	Conversation string            `json:"conversation,omitempty"`
	Thread       string            `json:"thread,omitempty"`
	Extra        map[string]string `json:"extra,omitempty"`
	// A schedule, and the chat binding its result goes to.
	ScheduleID     string `json:"schedule_id,omitempty"`
	ReplyBindingID string `json:"reply_binding_id,omitempty"`
	// A card.
	CardID string `json:"card_id,omitempty"`
	// A file in a watched folder.
	BindingID string `json:"binding_id,omitempty"`
	FileID    string `json:"file_id,omitempty"`
}

// KeeraChat labels a chat task from Keera Chat. It has no connection:
// Keera Chat reads the result itself.
const KeeraChat = "Keera Chat"

// OpenWebUI labels a chat task from Open WebUI. Its connector takes no
// reply: Open WebUI waits for the answer.
const OpenWebUI = "Open WebUI"

type Task struct {
	ID        string `json:"id"`
	OrgID     string `json:"-"`
	AgentID   string `json:"agent_id"`
	AgentName string `json:"agent_name"`
	AgentIcon string `json:"agent_icon"`
	// AgentOwnerID is empty once the agent is deleted: nobody owns it then.
	AgentOwnerID  string     `json:"-"`
	Source        string     `json:"source"`
	Origin        Origin     `json:"-"`
	OriginLabel   string     `json:"origin_label"`
	DedupeKey     *string    `json:"-"`
	Conversation  string     `json:"-"`
	Prompt        string     `json:"prompt"`
	Context       string     `json:"context"`
	RequestedBy   string     `json:"requested_by"`
	RequestedByID string     `json:"-"`
	State         string     `json:"state"`
	Result        string     `json:"result"`
	Error         string     `json:"error"`
	Delivered     bool       `json:"delivered"`
	CreatedAt     time.Time  `json:"created_at"`
	StartedAt     *time.Time `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	Deadline      *time.Time `json:"-"`
	// Attachments are stored with a new task. Reading a task leaves them
	// out: they can be megabytes. See TaskAttachments.
	Attachments protocol.Attachments `json:"-"`
	// History is the chat so far, when the app that sent the message keeps
	// it. Left out like Attachments; see TaskHistory.
	History []protocol.Turn `json:"-"`
}

func (t Task) Finished() bool {
	return t.State == TaskSucceeded || t.State == TaskFailed || t.State == TaskCancelled
}

const taskSelect = `SELECT t.id, t.org_id, t.agent_id, coalesce(a.name, ''), coalesce(a.icon, ''),
	coalesce(CASE WHEN a.deleted_at IS NULL THEN a.owner_id END, ''), t.source, t.origin,
	t.dedupe_key, t.conversation, t.prompt, t.context, t.requested_by, t.requested_by_id, t.state,
	t.result, t.error, t.delivered, t.created_at, t.started_at, t.finished_at, t.deadline
	FROM tasks t LEFT JOIN agents a ON a.id = t.agent_id`

func scanTask(row pgx.Row) (Task, error) {
	var t Task
	var origin []byte
	err := row.Scan(&t.ID, &t.OrgID, &t.AgentID, &t.AgentName, &t.AgentIcon, &t.AgentOwnerID, &t.Source,
		&origin, &t.DedupeKey,
		&t.Conversation, &t.Prompt, &t.Context, &t.RequestedBy, &t.RequestedByID, &t.State,
		&t.Result, &t.Error, &t.Delivered, &t.CreatedAt, &t.StartedAt, &t.FinishedAt, &t.Deadline)
	if err != nil {
		return t, notFound(err)
	}
	_ = json.Unmarshal(origin, &t.Origin)
	t.OriginLabel = t.Origin.Label
	return t, nil
}

func (s *Store) queryTasks(ctx context.Context, tail string, args ...any) ([]Task, error) {
	return queryAll(ctx, s, scanTask, taskSelect+` `+tail, args...)
}

// CreateTask queues a task. A task with a dedupe key the agent has seen
// before returns ErrConflict, so a redelivered webhook does nothing.
func (s *Store) CreateTask(ctx context.Context, t Task) (Task, error) {
	if _, err := s.pool.Exec(ctx, insertTask, taskArgs(t)...); err != nil {
		return Task{}, conflict(err)
	}
	return s.Task(ctx, t.ID)
}

const insertTask = `INSERT INTO tasks (id, org_id, agent_id, source, origin,
	dedupe_key, conversation, prompt, context, requested_by, requested_by_id, attachments, history)
	VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`

func taskArgs(t Task) []any {
	origin, _ := json.Marshal(t.Origin)
	var attachments []byte
	if !t.Attachments.Empty() {
		attachments, _ = json.Marshal(t.Attachments)
	}
	var history []byte
	if len(t.History) > 0 {
		history, _ = json.Marshal(t.History)
	}
	return []any{
		t.ID, t.OrgID, t.AgentID, t.Source, origin, t.DedupeKey, t.Conversation, t.Prompt,
		t.Context, t.RequestedBy, t.RequestedByID, attachments, history,
	}
}

// TaskAttachments are what was attached to a task's message, for the
// runtime.
func (s *Store) TaskAttachments(ctx context.Context, id string) (protocol.Attachments, error) {
	var raw []byte
	var out protocol.Attachments
	err := s.pool.QueryRow(ctx, `SELECT attachments FROM tasks WHERE id = $1`, id).Scan(&raw)
	if err != nil {
		return out, notFound(err)
	}
	if raw != nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

// TaskHistory is the chat before a task's message, for the runtime, when
// the app that sent it keeps the chat.
func (s *Store) TaskHistory(ctx context.Context, id string) ([]protocol.Turn, error) {
	var raw []byte
	var out []protocol.Turn
	err := s.pool.QueryRow(ctx, `SELECT history FROM tasks WHERE id = $1`, id).Scan(&raw)
	if err != nil {
		return out, notFound(err)
	}
	if raw != nil {
		err = json.Unmarshal(raw, &out)
	}
	return out, err
}

// Attached names what was attached to a task's message, for the panel.
type Attached struct {
	Images int      `json:"images"`
	Files  []string `json:"files"`
}

func (s *Store) TaskAttached(ctx context.Context, id string) (Attached, error) {
	var out Attached
	err := s.pool.QueryRow(ctx, `SELECT coalesce(jsonb_array_length(attachments->'images'), 0),
		coalesce(ARRAY(SELECT jsonb_array_elements(attachments->'files')->>'name'), '{}')
		FROM tasks WHERE id = $1`, id).Scan(&out.Images, &out.Files)
	return out, notFound(err)
}

func (s *Store) Task(ctx context.Context, id string) (Task, error) {
	return scanTask(s.pool.QueryRow(ctx, taskSelect+` WHERE t.id = $1`, id))
}

// DedupedTask is the agent's task with the dedupe key.
func (s *Store) DedupedTask(ctx context.Context, agentID, key string) (Task, error) {
	return scanTask(s.pool.QueryRow(ctx, taskSelect+` WHERE t.agent_id = $1 AND t.dedupe_key = $2`,
		agentID, key))
}

// TaskQuery narrows a task list. Empty fields do not narrow.
type TaskQuery struct {
	OrgID   string
	AgentID string
	State   string
	Source  string
	Before  *time.Time
	// Limit is 50 when unset, and at most 200.
	Limit int
	// ViewerID, when set, keeps the tasks a member may see: those they asked
	// for, by id or by ViewerEmail, and those of agents they own.
	ViewerID    string
	ViewerEmail string
}

func (s *Store) Tasks(ctx context.Context, q TaskQuery) ([]Task, error) {
	if q.Limit <= 0 || q.Limit > 200 {
		q.Limit = 50
	}
	return s.queryTasks(ctx, taskScope+`
		AND ($5 = '' OR t.state = $5) AND ($6 = '' OR t.source = $6)
		AND ($7::timestamptz IS NULL OR t.created_at < $7)
		ORDER BY t.created_at DESC LIMIT $8`,
		q.OrgID, q.AgentID, q.ViewerID, q.ViewerEmail, q.State, q.Source, q.Before, q.Limit)
}

// taskScope keeps an organisation's tasks, of one agent when $2 is set, and
// those the viewer $3 (with email $4) may see when $3 is set. Tasks and
// TaskFacets share it, so both apply the same rule as canSeeTask in the API.
const taskScope = `WHERE t.org_id = $1 AND ($2 = '' OR t.agent_id = $2)
		AND ($3 = '' OR t.requested_by_id = $3 OR t.requested_by = $4
			OR (a.owner_id = $3 AND a.deleted_at IS NULL))`

// TaskFacets are the agents, states and sources a task list has tasks of,
// so the panel offers only filters that find something.
type TaskFacets struct {
	Agents  []TaskAgent `json:"agents"`
	States  []string    `json:"states"`
	Sources []string    `json:"sources"`
}

// TaskAgent names an agent that has tasks, deleted or not.
type TaskAgent struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TaskFacets reads the facets of the tasks q would list, all pages of them.
// Only OrgID, AgentID and the viewer narrow them.
func (s *Store) TaskFacets(ctx context.Context, q TaskQuery) (TaskFacets, error) {
	f := TaskFacets{Agents: []TaskAgent{}, States: []string{}, Sources: []string{}}
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT t.agent_id, coalesce(a.name, ''), t.state, t.source
		FROM tasks t LEFT JOIN agents a ON a.id = t.agent_id
		`+taskScope,
		q.OrgID, q.AgentID, q.ViewerID, q.ViewerEmail)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var agent TaskAgent
		var state, source string
		if err := rows.Scan(&agent.ID, &agent.Name, &state, &source); err != nil {
			return f, err
		}
		if !slices.ContainsFunc(f.Agents, func(a TaskAgent) bool { return a.ID == agent.ID }) {
			f.Agents = append(f.Agents, agent)
		}
		if !slices.Contains(f.States, state) {
			f.States = append(f.States, state)
		}
		if !slices.Contains(f.Sources, source) {
			f.Sources = append(f.Sources, source)
		}
	}
	return f, rows.Err()
}

// ClaimTask starts an agent's oldest queued task, if it has none running.
// One task runs at a time per agent: its container is one machine with one
// workspace.
func (s *Store) ClaimTask(ctx context.Context, agentID string, timeout time.Duration) (Task, error) {
	var id string
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialises claims per agent across replicas.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM agents WHERE id = $1 FOR UPDATE`, agentID); err != nil {
			return err
		}
		var running bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks
			WHERE agent_id = $1 AND state = 'running')`, agentID).Scan(&running); err != nil {
			return err
		}
		if running {
			return pgx.ErrNoRows
		}
		return tx.QueryRow(ctx, `UPDATE tasks SET state = 'running', started_at = now(),
			deadline = now() + $2::interval
			WHERE id = (SELECT id FROM tasks WHERE agent_id = $1 AND state = 'queued'
				ORDER BY created_at LIMIT 1)
			RETURNING id`, agentID, timeout.String()).Scan(&id)
	})
	if err != nil {
		return Task{}, notFound(err)
	}
	return s.Task(ctx, id)
}

// RunningTask is the task an agent works on now, so a runtime that
// restarted mid-task picks it up again instead of leaving it hanging.
func (s *Store) RunningTask(ctx context.Context, agentID string) (Task, error) {
	return scanTask(s.pool.QueryRow(ctx, taskSelect+` WHERE t.agent_id = $1 AND t.state = 'running'
		LIMIT 1`, agentID))
}

// FinishTask ends a queued or running task, as a cancel does. It reports
// false when the task had already ended.
func (s *Store) FinishTask(ctx context.Context, id, state, result, errText string) (bool, error) {
	return s.endTask(ctx, id, state, result, errText, `state IN ('queued', 'running')`)
}

// CompleteTask ends a running task with its result. It reports false when
// the task was not running, such as one cancelled meanwhile, or one no
// runtime claimed.
func (s *Store) CompleteTask(ctx context.Context, id, state, result, errText string) (bool, error) {
	return s.endTask(ctx, id, state, result, errText, `state = 'running'`)
}

func (s *Store) endTask(ctx context.Context, id, state, result, errText, from string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE tasks SET state = $2, result = $3, error = $4,
		finished_at = now() WHERE id = $1 AND `+from, id, state, result, errText)
	return tag.RowsAffected() == 1, err
}

// ExpireTasks fails running tasks past their deadline.
func (s *Store) ExpireTasks(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `UPDATE tasks SET state = 'failed', finished_at = now(),
		error = 'the task took longer than it may; ask again, or split it into smaller tasks'
		WHERE state = 'running' AND deadline < now() RETURNING id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// FailQueuedTasks fails an agent's tasks queued before a time, as when its
// container could not start for that long. It returns how many it failed.
func (s *Store) FailQueuedTasks(ctx context.Context, agentID string, before time.Time, reason string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE tasks SET state = 'failed', error = $3, finished_at = now()
		WHERE agent_id = $1 AND state = 'queued' AND created_at < $2`, agentID, before, reason)
	return tag.RowsAffected(), err
}

// Undelivered are finished tasks whose result has not gone back yet, and is
// due to be tried.
func (s *Store) Undelivered(ctx context.Context) ([]Task, error) {
	return s.queryTasks(ctx, `WHERE NOT t.delivered AND t.state IN ('succeeded', 'failed', 'cancelled')
		AND (t.deliver_after IS NULL OR t.deliver_after <= now())
		ORDER BY t.finished_at LIMIT 100`)
}

// MarkDelivered claims a delivery; only one replica gets true.
func (s *Store) MarkDelivered(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE tasks SET delivered = true WHERE id = $1 AND NOT delivered`, id)
	return tag.RowsAffected() == 1, err
}

// UnmarkDelivered hands a claimed delivery back, for one that failed before
// anything went out. It is tried again after as long as the task has been
// finished, between 30 seconds and 10 minutes, so the ones that keep failing
// do not crowd out the rest.
func (s *Store) UnmarkDelivered(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET delivered = false,
		deliver_after = now() + least(greatest(now() - coalesce(finished_at, now()),
			interval '30 seconds'), interval '10 minutes')
		WHERE id = $1`, id)
	return err
}

// Busy reports whether an agent has queued or running tasks.
func (s *Store) Busy(ctx context.Context, agentID string) (bool, error) {
	var busy bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE agent_id = $1
		AND state IN ('queued', 'running'))`, agentID).Scan(&busy)
	return busy, err
}

// CancelAgentTasks cancels everything an agent has not finished, as when it
// is stopped or deleted.
func (s *Store) CancelAgentTasks(ctx context.Context, agentID, reason string) error {
	_, err := s.pool.Exec(ctx, `UPDATE tasks SET state = 'cancelled', error = $2, finished_at = now()
		WHERE agent_id = $1 AND state IN ('queued', 'running')`, agentID, reason)
	return err
}

type TaskCounts struct {
	Queued    int `json:"queued"`
	Running   int `json:"running"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
}

// TaskCounts counts an organisation's tasks since a time, or one agent's when
// agentID is set.
func (s *Store) TaskCounts(ctx context.Context, orgID, agentID string, since time.Time) (TaskCounts, error) {
	var c TaskCounts
	err := s.pool.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE state = 'queued'), count(*) FILTER (WHERE state = 'running'),
		count(*) FILTER (WHERE state = 'succeeded'), count(*) FILTER (WHERE state = 'failed')
		FROM tasks WHERE org_id = $1 AND ($2 = '' OR agent_id = $2)
		AND (created_at > $3 OR state IN ('queued', 'running'))`,
		orgID, agentID, since).Scan(&c.Queued, &c.Running, &c.Succeeded, &c.Failed)
	return c, err
}

// TaskPoint is how many tasks came in during one hour or day, and how many of
// them failed.
type TaskPoint struct {
	At     time.Time `json:"at"`
	Tasks  int       `json:"tasks"`
	Failed int       `json:"failed"`
}

// TaskSeries counts an organisation's tasks, or one agent's when agentID is
// set, per hour or per day since a time, with hours and days read in loc.
// Empty ones are there too, as zeroes, so a chart has no gaps.
func (s *Store) TaskSeries(ctx context.Context, orgID, agentID string, since time.Time, daily bool, loc *time.Location) ([]TaskPoint, error) {
	at := Buckets(since, time.Now(), daily, loc)
	return series(ctx, s, at, func(p *TaskPoint) (*time.Time, []any) {
		return &p.At, []any{&p.Tasks, &p.Failed}
	}, `SELECT date_trunc($2, created_at, $3), count(*),
		count(*) FILTER (WHERE state = 'failed')
		FROM tasks WHERE org_id = $1 AND ($5 = '' OR agent_id = $5) AND created_at >= $4 GROUP BY 1`,
		orgID, BucketUnit(daily), loc.String(), at[0], agentID)
}

// series runs a query of one row per hour or day, its time first, and gives
// each of the buckets at a point: the row for it, or zeroes, so a chart has
// no gaps. fields names where a point keeps its time and the rest of a row.
func series[T any](ctx context.Context, s *Store, at []time.Time,
	fields func(*T) (*time.Time, []any), sql string, args ...any,
) ([]T, error) {
	rows, err := s.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var p T
	when, rest := fields(&p)
	byTime := map[int64]T{}
	if _, err := pgx.ForEachRow(rows, append([]any{when}, rest...), func() error {
		byTime[when.Unix()] = p
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]T, len(at))
	for i, t := range at {
		out[i] = byTime[t.Unix()]
		when, _ := fields(&out[i])
		*when = t
	}
	return out, nil
}

// Buckets lists every hour, or every day read in loc, from the one since is
// in to the one now is in.
func Buckets(since, now time.Time, daily bool, loc *time.Location) []time.Time {
	since = since.In(loc)
	t := time.Date(since.Year(), since.Month(), since.Day(), since.Hour(), 0, 0, 0, loc)
	next := func(t time.Time) time.Time { return t.Add(time.Hour) }
	if daily {
		t = time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, loc)
		next = func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc) }
	}
	out := []time.Time{t}
	for t = next(t); !t.After(now); t = next(t) {
		out = append(out, t)
	}
	return out
}

// BucketUnit names the buckets of Buckets, as date_trunc takes them.
func BucketUnit(daily bool) string {
	if daily {
		return "day"
	}
	return "hour"
}

type Event struct {
	ID   int64           `json:"id"`
	Kind string          `json:"kind"`
	Text string          `json:"text"`
	Data json.RawMessage `json:"data,omitempty"`
	At   time.Time       `json:"at"`
}

func (s *Store) AddEvents(ctx context.Context, taskID string, events []Event) error {
	batch := &pgx.Batch{}
	for _, e := range events {
		at := e.At
		if at.IsZero() {
			at = time.Now()
		}
		var data any
		if len(e.Data) > 0 && json.Valid(e.Data) {
			data = []byte(e.Data)
		}
		batch.Queue(`INSERT INTO task_events (task_id, kind, text, data, at) VALUES ($1,$2,$3,$4,$5)`,
			taskID, e.Kind, e.Text, data, at)
	}
	return s.pool.SendBatch(ctx, batch).Close()
}

// EventCount is how many events a task has.
func (s *Store) EventCount(ctx context.Context, taskID string) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM task_events WHERE task_id = $1`, taskID).Scan(&n)
	return n, err
}

func (s *Store) Events(ctx context.Context, taskID string, after int64) ([]Event, error) {
	return queryAll(ctx, s, func(row pgx.Row) (Event, error) {
		var e Event
		var data []byte
		err := row.Scan(&e.ID, &e.Kind, &e.Text, &data, &e.At)
		e.Data = data
		return e, err
	}, `SELECT id, kind, text, data, at FROM task_events
		WHERE task_id = $1 AND id > $2 ORDER BY id LIMIT 1000`, taskID, after)
}

// TaskRetention is how long finished tasks are kept.
const TaskRetention = 90 * 24 * time.Hour

// PruneTasks deletes finished tasks older than the retention, with their
// events.
func (s *Store) PruneTasks(ctx context.Context, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM tasks WHERE finished_at < $1`, before)
	return tag.RowsAffected(), err
}

// Started reports whether an organisation has had a task, which ends the
// panel's getting started guide. Old tasks are pruned, so an agent older than
// the retention counts too: the guide must not come back to an organisation
// whose agents have been idle a while.
func (s *Store) Started(ctx context.Context, orgID string, now time.Time) (bool, error) {
	var started bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE org_id = $1)
		OR EXISTS (SELECT 1 FROM agents WHERE org_id = $1 AND kind = 'agent' AND created_at < $2)`,
		orgID, now.Add(-TaskRetention)).Scan(&started)
	return started, err
}

// SetupCounts counts an organisation's agents and connections, for the
// getting started guide.
func (s *Store) SetupCounts(ctx context.Context, orgID string) (agents, connections int, err error) {
	err = s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM agents WHERE org_id = $1 AND kind = 'agent' AND deleted_at IS NULL),
		(SELECT count(*) FROM connections WHERE org_id = $1)`, orgID).Scan(&agents, &connections)
	return agents, connections, err
}

// Gauges is the state /metrics reports, as the database has it now.
type Gauges struct {
	// Machines counts agents and workspaces that are not deleted, by kind
	// and state.
	Machines map[[2]string]int
	Queued   int
	Running  int
	// OldestQueued is when the oldest queued task came in, if any is.
	OldestQueued *time.Time
	Undelivered  int
}

// Gauges reads the state /metrics reports. Each count is its own query, so
// each uses its partial index.
func (s *Store) Gauges(ctx context.Context) (Gauges, error) {
	g := Gauges{Machines: map[[2]string]int{}}
	rows, err := s.pool.Query(ctx,
		`SELECT kind, state, count(*) FROM agents WHERE deleted_at IS NULL GROUP BY 1, 2`)
	if err != nil {
		return g, err
	}
	var kind, state string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&kind, &state, &n}, func() error {
		g.Machines[[2]string{kind, state}] = n
		return nil
	}); err != nil {
		return g, err
	}
	err = s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM tasks WHERE state = 'queued'),
		(SELECT count(*) FROM tasks WHERE state = 'running'),
		(SELECT min(created_at) FROM tasks WHERE state = 'queued'),
		(SELECT count(*) FROM tasks WHERE NOT delivered AND state IN ('succeeded', 'failed', 'cancelled'))`).
		Scan(&g.Queued, &g.Running, &g.OldestQueued, &g.Undelivered)
	return g, err
}

// OrgSummary is one organisation as an operator's overview shows it.
type OrgSummary struct {
	Agents            int `json:"agents"`
	AgentsRunning     int `json:"agents_running"`
	AgentsFailed      int `json:"agents_failed"`
	Workspaces        int `json:"workspaces"`
	WorkspacesRunning int `json:"workspaces_running"`
	// Tasks and TasksFailed count the tasks since the time asked for.
	Tasks       int        `json:"tasks"`
	TasksFailed int        `json:"tasks_failed"`
	LastTaskAt  *time.Time `json:"last_task_at"`
}

// OrgSummaries counts the machines of every organisation, and their tasks
// since a time, by organisation. One with nothing is left out.
func (s *Store) OrgSummaries(ctx context.Context, since time.Time) (map[string]OrgSummary, error) {
	out := map[string]OrgSummary{}
	rows, err := s.pool.Query(ctx, `SELECT org_id,
		count(*) FILTER (WHERE kind = 'agent'),
		count(*) FILTER (WHERE kind = 'agent' AND state IN ('running', 'starting')),
		count(*) FILTER (WHERE kind = 'agent' AND state = 'failed'),
		count(*) FILTER (WHERE kind = 'workspace'),
		count(*) FILTER (WHERE kind = 'workspace' AND state IN ('running', 'starting'))
		FROM agents WHERE deleted_at IS NULL GROUP BY org_id`)
	if err != nil {
		return nil, err
	}
	var org string
	var o OrgSummary
	if _, err := pgx.ForEachRow(rows, []any{
		&org, &o.Agents, &o.AgentsRunning, &o.AgentsFailed,
		&o.Workspaces, &o.WorkspacesRunning,
	}, func() error {
		out[org] = o
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `SELECT org_id, count(*), count(*) FILTER (WHERE state = 'failed'),
		max(created_at) FROM tasks WHERE created_at > $1 GROUP BY org_id`, since)
	if err != nil {
		return nil, err
	}
	var tasks, failed int
	var last time.Time
	_, err = pgx.ForEachRow(rows, []any{&org, &tasks, &failed, &last}, func() error {
		o, at := out[org], last
		o.Tasks, o.TasksFailed, o.LastTaskAt = tasks, failed, &at
		out[org] = o
		return nil
	})
	return out, err
}
