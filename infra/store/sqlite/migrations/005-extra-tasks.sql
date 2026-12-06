ALTER TABLE chats ADD COLUMN parent_chat_id TEXT REFERENCES chats(id) ON DELETE CASCADE;
CREATE INDEX chats_parent ON chats(parent_chat_id, user_id);
DROP INDEX runs_active_workspace;
CREATE UNIQUE INDEX runs_active_workspace ON runs(workspace_id) WHERE status IN ('running','unknown');
