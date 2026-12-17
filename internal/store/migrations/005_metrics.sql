-- Host metrics history: averages per minute (res 60, kept a day) and per 15 minutes (res 900, kept 30 days).
-- t is the bucket start in Unix milliseconds.
CREATE TABLE metrics (
  host_id   INTEGER NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
  res       INTEGER NOT NULL,
  t         INTEGER NOT NULL,
  cpu       REAL NOT NULL,
  iowait    REAL NOT NULL,
  steal     REAL NOT NULL,
  mem_used  INTEGER NOT NULL,
  mem_total INTEGER NOT NULL,
  load1     REAL NOT NULL,
  rx        REAL NOT NULL,
  tx        REAL NOT NULL,
  disk_r    REAL NOT NULL,
  disk_w    REAL NOT NULL,
  PRIMARY KEY (host_id, res, t)
) WITHOUT ROWID;
