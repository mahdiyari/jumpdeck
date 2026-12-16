CREATE TABLE user (
  id              INTEGER PRIMARY KEY CHECK (id = 1),
  kdf_salt        BLOB NOT NULL,
  wrapped_dek     BLOB NOT NULL,
  dek_check       BLOB NOT NULL,
  totp_secret_enc BLOB
);

CREATE TABLE credentials (
  id         INTEGER PRIMARY KEY,
  name       TEXT NOT NULL,
  kind       TEXT NOT NULL CHECK (kind IN ('key', 'password')),
  public_key TEXT NOT NULL DEFAULT '',
  secret_enc BLOB NOT NULL
);

CREATE TABLE hosts (
  id              INTEGER PRIMARY KEY,
  name            TEXT NOT NULL,
  hostname        TEXT NOT NULL,
  port            INTEGER NOT NULL DEFAULT 22,
  username        TEXT NOT NULL,
  auth            TEXT NOT NULL CHECK (auth IN ('agent', 'credential')),
  credential_id   INTEGER REFERENCES credentials(id),
  jump_host_id    INTEGER REFERENCES hosts(id) ON DELETE SET NULL,
  group_name      TEXT NOT NULL DEFAULT '',
  tags            TEXT NOT NULL DEFAULT '[]',
  sort            INTEGER NOT NULL DEFAULT 0,
  metrics_enabled INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE known_hosts (
  host               TEXT NOT NULL,
  port               INTEGER NOT NULL,
  key_type           TEXT NOT NULL,
  key_b64            TEXT NOT NULL,
  fingerprint_sha256 TEXT NOT NULL,
  first_seen         INTEGER NOT NULL,
  PRIMARY KEY (host, port)
);

CREATE TABLE tunnels (
  id        INTEGER PRIMARY KEY,
  host_id   INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  kind      TEXT NOT NULL CHECK (kind IN ('L', 'R', 'D')),
  bind_addr TEXT NOT NULL DEFAULT '127.0.0.1',
  bind_port INTEGER NOT NULL,
  dest_host TEXT NOT NULL DEFAULT '',
  dest_port INTEGER NOT NULL DEFAULT 0,
  autostart INTEGER NOT NULL DEFAULT 0
);
