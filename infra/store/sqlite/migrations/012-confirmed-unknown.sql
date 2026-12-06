ALTER TABLE runs ADD COLUMN unknown_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (unknown_confirmed IN (0, 1));
