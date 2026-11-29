package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// UsagePoint is what one agent or workspace did in one hour or day: its
// tasks and its machine time. It names the machine as it is now, so its use
// counts under its project and owner of today.
type UsagePoint struct {
	At         time.Time
	AgentID    string
	Name       string
	Kind       string
	ProjectID  string
	OwnerID    string
	OwnerEmail string
	OwnerName  string
	Deleted    bool
	Tasks      int64
	Failed     int64
	MachineUse
}

// Usage lists each machine's tasks and machine time in an organisation since
// from, per hour or per day read in loc, deleted machines too. Only hours or
// days with something in them are listed.
func (s *Store) Usage(ctx context.Context, orgID string, from time.Time, daily bool, loc *time.Location) ([]UsagePoint, error) {
	return queryAll(ctx, s, func(r pgx.Row) (UsagePoint, error) {
		var p UsagePoint
		err := r.Scan(&p.At, &p.AgentID, &p.Name, &p.Kind, &p.ProjectID, &p.OwnerID, &p.OwnerEmail,
			&p.OwnerName, &p.Deleted, &p.Tasks, &p.Failed,
			&p.CPUMilliSeconds, &p.MemoryMiBSeconds, &p.DiskMiBSeconds)
		return p, err
	}, `WITH t AS (
		    SELECT date_trunc($2, created_at, $3) AS at, agent_id, count(*) AS tasks,
		           count(*) FILTER (WHERE state = 'failed') AS failed
		    FROM tasks WHERE org_id = $1 AND created_at >= $4 GROUP BY 1, 2
		), m AS (
		    SELECT date_trunc($2, hour, $3) AS at, agent_id, sum(cpu_milli_seconds) AS cpu,
		           sum(memory_mib_seconds) AS memory, sum(disk_mib_seconds) AS disk
		    FROM machine_usage WHERE org_id = $1 AND hour >= $4 GROUP BY 1, 2
		)
		SELECT coalesce(t.at, m.at), a.id, a.name, a.kind, a.project_id, a.owner_id,
		       a.owner_email, a.owner_name, a.deleted_at IS NOT NULL,
		       coalesce(t.tasks, 0), coalesce(t.failed, 0), coalesce(m.cpu, 0)::bigint,
		       coalesce(m.memory, 0)::bigint, coalesce(m.disk, 0)::bigint
		FROM t FULL JOIN m ON m.at = t.at AND m.agent_id = t.agent_id
		JOIN agents a ON a.id = coalesce(t.agent_id, m.agent_id)
		ORDER BY 1, 2`,
		orgID, BucketUnit(daily), loc.String(), from)
}

// WorkspacePoint is what one workspace did in one hour or day: its machine
// time, and how often someone connected to it.
type WorkspacePoint struct {
	At time.Time
	// Connections counts each port connected to in an hour once, as the
	// audit log keeps them.
	Connections int64
	// RunningHours counts the hours the machine ran in, for any part of them.
	RunningHours int64
	MachineUse
}

// WorkspaceSeries lists a workspace's machine time and connections per hour,
// or per day read in loc, from the one since is in. Empty ones are there
// too, as zeroes, so a chart has no gaps.
func (s *Store) WorkspaceSeries(ctx context.Context, orgID, agentID string, since time.Time, daily bool, loc *time.Location) ([]WorkspacePoint, error) {
	at := Buckets(since, time.Now(), daily, loc)
	rows, err := s.pool.Query(ctx, `WITH m AS (
		    SELECT date_trunc($2, hour, $3) AS at, sum(cpu_milli_seconds) AS cpu,
		           sum(memory_mib_seconds) AS memory, sum(disk_mib_seconds) AS disk,
		           count(*) FILTER (WHERE cpu_milli_seconds > 0) AS up
		    FROM machine_usage WHERE org_id = $1 AND agent_id = $4 AND hour >= $5 GROUP BY 1
		), c AS (
		    -- Each replica logs a port's first connection in an hour, so an
		    -- hour and port count once however many logged it.
		    SELECT date_trunc($2, h, $3) AS at, count(*) AS n
		    FROM (SELECT DISTINCT date_trunc('hour', at) AS h, detail->>'port'
		          FROM audit WHERE org_id = $1 AND action = 'workspace.connect'
		          AND target = $4 AND at >= $5) d
		    GROUP BY 1
		)
		SELECT coalesce(m.at, c.at), coalesce(c.n, 0), coalesce(m.up, 0), coalesce(m.cpu, 0)::bigint,
		       coalesce(m.memory, 0)::bigint, coalesce(m.disk, 0)::bigint
		FROM m FULL JOIN c ON c.at = m.at`,
		orgID, BucketUnit(daily), loc.String(), agentID, at[0])
	if err != nil {
		return nil, err
	}
	found := map[int64]WorkspacePoint{}
	var p WorkspacePoint
	if _, err := pgx.ForEachRow(rows, []any{
		&p.At, &p.Connections, &p.RunningHours, &p.CPUMilliSeconds, &p.MemoryMiBSeconds, &p.DiskMiBSeconds,
	}, func() error {
		found[p.At.Unix()] = p
		return nil
	}); err != nil {
		return nil, err
	}
	out := make([]WorkspacePoint, len(at))
	for i, t := range at {
		out[i] = found[t.Unix()]
		out[i].At = t
	}
	return out, nil
}
