ALTER TABLE hosts ADD COLUMN persist TEXT NOT NULL DEFAULT 'agent' CHECK (persist IN ('agent', 'tmux', 'off'));
ALTER TABLE term_sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'tmux' CHECK (kind IN ('tmux', 'agent'));
