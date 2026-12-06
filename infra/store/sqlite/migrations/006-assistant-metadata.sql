ALTER TABLE chats ADD COLUMN auto_title INTEGER NOT NULL DEFAULT 0 CHECK (auto_title IN (0, 1));
ALTER TABLE runs ADD COLUMN assistant_metadata TEXT NOT NULL DEFAULT '';
CREATE INDEX runs_pending_metadata ON runs(updated_at, id) WHERE assistant_metadata = 'pending';
