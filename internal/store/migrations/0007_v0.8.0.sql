-- What v0.8.0 changes in the schema.

-- An agent's other models are one list to the person choosing them. The
-- control plane sorts them by kind as it saves them, so an agent may have
-- several transcription models, as it may have several models to ask.
ALTER TABLE agents ADD COLUMN transcription_models text[] NOT NULL DEFAULT '{}';
UPDATE agents SET transcription_models = ARRAY[transcription_model] WHERE transcription_model <> '';
ALTER TABLE agents DROP COLUMN transcription_model;

-- 'inbox' makes each new email in a mailbox a task, and lets the agent use
-- the connector's tools as 'write' does.
ALTER TABLE bindings DROP CONSTRAINT bindings_mode_check;
ALTER TABLE bindings ADD CONSTRAINT bindings_mode_check
    CHECK (mode IN ('chat', 'watch', 'files', 'repo', 'read', 'write', 'inbox'));
