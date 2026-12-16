-- What v0.8.0 changes in the schema.

-- 'inbox' makes each new email in a mailbox a task, and lets the agent use
-- the connector's tools as 'write' does.
ALTER TABLE bindings DROP CONSTRAINT bindings_mode_check;
ALTER TABLE bindings ADD CONSTRAINT bindings_mode_check
    CHECK (mode IN ('chat', 'watch', 'files', 'repo', 'read', 'write', 'inbox'));
