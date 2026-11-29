package store

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// A Skill is know-how agents read when a task needs it, in the Agent Skills
// format. It belongs to the organisation: everyone in it may read it and
// give it to their agents, and its creator and administrators change it.
type Skill struct {
	ID          string `json:"id"`
	OrgID       string `json:"-"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Body and Files are left out of lists.
	Body        string            `json:"body,omitempty"`
	Files       map[string]string `json:"files,omitempty"`
	CreatedBy   string            `json:"created_by"`
	CreatedByID string            `json:"-"`
	UpdatedBy   string            `json:"updated_by"`
	CreatedAt   time.Time         `json:"created_at"`
	UpdatedAt   time.Time         `json:"updated_at"`
	// Users are the agents and workspaces it is given to.
	Users []SkillUser `json:"-"`
}

// Version changes with each edit; runtimes fetch a skill again when it does.
func (k Skill) Version() string { return strconv.FormatInt(k.UpdatedAt.UnixMicro(), 36) }

// SkillUser is an agent or a workspace a skill is given to.
type SkillUser struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Icon    string `json:"icon"`
	OwnerID string `json:"-"`
}

const skillColumns = `k.id, k.org_id, k.name, k.description, k.body, k.files, k.created_by,
	k.created_by_id, k.updated_by, k.created_at, k.updated_at`

// skillSummary leaves out the body and files, which lists do not show.
const skillSummary = `k.id, k.org_id, k.name, k.description, '', '{}'::jsonb, k.created_by,
	k.created_by_id, k.updated_by, k.created_at, k.updated_at`

func scanSkill(row pgx.Row) (Skill, error) {
	var k Skill
	var files []byte
	err := row.Scan(&k.ID, &k.OrgID, &k.Name, &k.Description, &k.Body, &files, &k.CreatedBy,
		&k.CreatedByID, &k.UpdatedBy, &k.CreatedAt, &k.UpdatedAt)
	if err != nil {
		return k, notFound(err)
	}
	_ = json.Unmarshal(files, &k.Files)
	if len(k.Files) == 0 {
		k.Files = nil
	}
	return k, nil
}

func filesJSON(files map[string]string) []byte {
	if files == nil {
		files = map[string]string{}
	}
	raw, _ := json.Marshal(files)
	return raw
}

// CreateSkill stores a skill. A name taken in the organisation is
// ErrConflict.
func (s *Store) CreateSkill(ctx context.Context, k Skill) (Skill, error) {
	_, err := s.pool.Exec(ctx, `INSERT INTO skills (id, org_id, name, description, body, files,
		created_by, created_by_id, updated_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$7)`,
		k.ID, k.OrgID, k.Name, k.Description, k.Body, filesJSON(k.Files), k.CreatedBy, k.CreatedByID)
	if err != nil {
		return Skill{}, conflict(err)
	}
	return s.Skill(ctx, k.ID)
}

// UpdateSkill writes a skill's name, description, body and files.
func (s *Store) UpdateSkill(ctx context.Context, k Skill) (Skill, error) {
	if err := one(s.pool.Exec(ctx, `UPDATE skills SET name = $2, description = $3, body = $4,
		files = $5, updated_by = $6, updated_at = now() WHERE id = $1`,
		k.ID, k.Name, k.Description, k.Body, filesJSON(k.Files), k.UpdatedBy)); err != nil {
		return Skill{}, err
	}
	return s.Skill(ctx, k.ID)
}

func (s *Store) DeleteSkill(ctx context.Context, id string) error {
	return one(s.pool.Exec(ctx, `DELETE FROM skills WHERE id = $1`, id))
}

// Skill loads a skill whole, with its users.
func (s *Store) Skill(ctx context.Context, id string) (Skill, error) {
	k, err := scanSkill(s.pool.QueryRow(ctx, `SELECT `+skillColumns+` FROM skills k WHERE k.id = $1`, id))
	if err != nil {
		return k, err
	}
	list, err := s.withUsers(ctx, []Skill{k})
	if err != nil {
		return Skill{}, err
	}
	return list[0], nil
}

// Skills lists an organisation's skills by name, without their bodies and
// files.
func (s *Store) Skills(ctx context.Context, orgID string) ([]Skill, error) {
	list, err := queryAll(ctx, s, scanSkill, `SELECT `+skillSummary+` FROM skills k
		WHERE k.org_id = $1 ORDER BY k.name`, orgID)
	if err != nil {
		return nil, err
	}
	return s.withUsers(ctx, list)
}

// withUsers fills in the agents and workspaces each skill is given to.
func (s *Store) withUsers(ctx context.Context, list []Skill) ([]Skill, error) {
	ids := make([]string, len(list))
	at := make(map[string]int, len(list))
	for i, k := range list {
		ids[i] = k.ID
		at[k.ID] = i
		list[i].Users = []SkillUser{}
	}
	type row struct {
		skill string
		u     SkillUser
	}
	rows, err := queryAll(ctx, s, func(r pgx.Row) (row, error) {
		var x row
		err := r.Scan(&x.skill, &x.u.ID, &x.u.Kind, &x.u.Name, &x.u.Icon, &x.u.OwnerID)
		return x, err
	}, `SELECT g.skill_id, a.id, a.kind, a.name, a.icon, a.owner_id
		FROM agent_skills g JOIN agents a ON a.id = g.agent_id AND a.deleted_at IS NULL
		WHERE g.skill_id = ANY($1) ORDER BY lower(a.name)`, ids)
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		i := at[x.skill]
		list[i].Users = append(list[i].Users, x.u)
	}
	return list, nil
}

// AgentSkills are the skills an agent or a workspace has, by name, without
// their bodies and files. Only skills of its own organisation count.
func (s *Store) AgentSkills(ctx context.Context, agentID string) ([]Skill, error) {
	return queryAll(ctx, s, scanSkill, `SELECT `+skillSummary+` FROM skills k
		JOIN agent_skills g ON g.skill_id = k.id
		JOIN agents a ON a.id = g.agent_id AND a.org_id = k.org_id
		WHERE g.agent_id = $1 ORDER BY k.name`, agentID)
}

// AgentSkill loads one of an agent's skills whole, by name.
func (s *Store) AgentSkill(ctx context.Context, agentID, name string) (Skill, error) {
	return scanSkill(s.pool.QueryRow(ctx, `SELECT `+skillColumns+` FROM skills k
		JOIN agent_skills g ON g.skill_id = k.id
		JOIN agents a ON a.id = g.agent_id AND a.org_id = k.org_id
		WHERE g.agent_id = $1 AND k.name = $2`, agentID, name))
}

// SetAgentSkills gives an agent or a workspace exactly these skills. The
// caller checks they are of its organisation.
func (s *Store) SetAgentSkills(ctx context.Context, agentID string, skillIDs []string) error {
	skillIDs = emptyIfNil(skillIDs)
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM agent_skills WHERE agent_id = $1
			AND NOT (skill_id = ANY($2))`, agentID, skillIDs); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO agent_skills (agent_id, skill_id)
			SELECT $1, unnest($2::text[]) ON CONFLICT DO NOTHING`, agentID, skillIDs)
		return err
	})
}
