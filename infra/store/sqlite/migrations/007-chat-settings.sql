ALTER TABLE chats ADD COLUMN settings TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(settings));
