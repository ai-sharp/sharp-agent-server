ALTER TABLE runs ADD COLUMN local_project INTEGER NOT NULL DEFAULT 0 CHECK (local_project IN (0, 1));
