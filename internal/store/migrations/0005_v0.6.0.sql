-- What v0.6.0 changes in the schema.

-- A skill is know-how agents read when a task needs it, in the Agent Skills
-- format. It belongs to the organisation, and is given to agents and
-- workspaces.
CREATE TABLE skills (
    id            text PRIMARY KEY,
    org_id        text NOT NULL,
    -- Lowercase letters, digits and hyphens. It names the skill's folder, so
    -- it is unique in the organisation.
    name          text NOT NULL,
    -- What it does and when to use it. Agents choose skills by it.
    description   text NOT NULL,
    -- SKILL.md without its front matter.
    body          text NOT NULL,
    -- Its other files, text by path in its folder, such as
    -- {"references/prices.md": "..."}.
    files         jsonb NOT NULL DEFAULT '{}',
    -- Who created it may change it, besides administrators.
    created_by    text NOT NULL,
    created_by_id text NOT NULL,
    updated_by    text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX skills_org_name_idx ON skills (org_id, name);

CREATE TABLE agent_skills (
    agent_id   text NOT NULL REFERENCES agents (id) ON DELETE CASCADE,
    skill_id   text NOT NULL REFERENCES skills (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agent_id, skill_id)
);
CREATE INDEX agent_skills_skill_idx ON agent_skills (skill_id);

-- The chat so far, for a task from an app that sends all of it with each
-- message, such as Open WebUI: [{"role": "user", "content": "..."}, ...].
ALTER TABLE tasks ADD COLUMN history jsonb;

-- A workspace's page counts the connections to it in the audit log.
CREATE INDEX audit_connect_idx ON audit (target, at) WHERE action = 'workspace.connect';
