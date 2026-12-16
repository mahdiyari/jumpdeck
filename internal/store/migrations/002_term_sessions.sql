CREATE TABLE term_sessions (
  id      TEXT PRIMARY KEY,
  host_id INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  title   TEXT NOT NULL,
  created INTEGER NOT NULL
);
