CREATE TABLE snippets (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  host_id     INTEGER REFERENCES hosts(id) ON DELETE CASCADE,
  name_enc    BLOB NOT NULL,
  command_enc BLOB NOT NULL
);

CREATE TABLE command_history (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  host_id     INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  command_enc BLOB NOT NULL,
  at          INTEGER NOT NULL
);

CREATE TRIGGER trim_command_history AFTER INSERT ON command_history BEGIN
  DELETE FROM command_history WHERE id <= (
    SELECT id FROM command_history ORDER BY id DESC LIMIT 1 OFFSET 500
  );
END;
