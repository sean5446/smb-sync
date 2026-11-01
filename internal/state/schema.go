package state

// migrations are applied in order and are forward-only. Each one runs inside a
// transaction, and schema_version records how far the database has come.
//
// Never edit a migration that has shipped: add a new one. An edited migration
// silently diverges between a fresh database and an upgraded one.
var migrations = []string{
	// 1: baseline, plans, and the operational tables.
	`
CREATE TABLE schema_version (
  version    INTEGER NOT NULL,
  applied_at INTEGER NOT NULL
);

-- The baseline is what both sides looked like when they were last in sync.
-- It is not a cache: it is the only way to tell "added on one side" from
-- "deleted on the other", and without it two-way sync is guessing.
CREATE TABLE baseline (
  mapping_id          INTEGER NOT NULL,
  match_key           TEXT    NOT NULL,
  local_display_path  TEXT,
  local_kind          TEXT,
  local_size          INTEGER,
  local_mtime_ns      INTEGER,
  local_hash          TEXT,
  remote_display_path TEXT,
  remote_kind         TEXT,
  remote_size         INTEGER,
  remote_mtime_ns     INTEGER,
  remote_hash         TEXT,
  synced_at           INTEGER NOT NULL,
  PRIMARY KEY (mapping_id, match_key)
);

-- A resolution the user chose for one path, so a rescan does not re-ask.
-- The sizes and times record the state it was decided against: once either
-- side changes again the answer is void, so a stale choice can never silently
-- overwrite new data.
CREATE TABLE conflict_resolutions (
  mapping_id      INTEGER NOT NULL,
  match_key       TEXT    NOT NULL,
  resolution      TEXT    NOT NULL,
  local_size      INTEGER,
  local_mtime_ns  INTEGER,
  remote_size     INTEGER,
  remote_mtime_ns INTEGER,
  decided_at      INTEGER NOT NULL,
  PRIMARY KEY (mapping_id, match_key)
);

CREATE TABLE plans (
  id           TEXT    PRIMARY KEY,
  mapping_id   INTEGER NOT NULL,
  subpath      TEXT    NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  status       TEXT    NOT NULL,
  options_json TEXT    NOT NULL DEFAULT '{}',
  summary_json TEXT    NOT NULL
);

-- A plan is an ordered list, not a set: parents are created before children
-- and directories are removed after their contents.
CREATE TABLE plan_actions (
  plan_id      TEXT    NOT NULL REFERENCES plans(id) ON DELETE CASCADE,
  match_key    TEXT    NOT NULL,
  display_path TEXT    NOT NULL,
  action       TEXT    NOT NULL,
  rename_from  TEXT,
  seq          INTEGER NOT NULL,
  bytes_total  INTEGER NOT NULL DEFAULT 0,
  status       TEXT    NOT NULL,
  PRIMARY KEY (plan_id, match_key)
);

CREATE TABLE jobs (
  id          TEXT    PRIMARY KEY,
  kind        TEXT    NOT NULL,
  mapping_id  INTEGER,
  status      TEXT    NOT NULL,
  started_at  INTEGER NOT NULL,
  finished_at INTEGER,
  error       TEXT
);

-- Every operation is journalled before and after execution. source_size and
-- source_mtime_ns are recorded at the start so an interrupted copy can prove
-- the source is unchanged before resuming at an offset.
CREATE TABLE journal (
  id              INTEGER PRIMARY KEY,
  mapping_id      INTEGER NOT NULL,
  job_id          TEXT,
  match_key       TEXT    NOT NULL,
  display_path    TEXT    NOT NULL,
  action          TEXT    NOT NULL,
  source          TEXT,
  destination     TEXT,
  stage_path      TEXT,
  backup_path     TEXT,
  source_size     INTEGER,
  source_mtime_ns INTEGER,
  bytes_done      INTEGER NOT NULL DEFAULT 0,
  bytes_total     INTEGER,
  status          TEXT    NOT NULL,
  started_at      INTEGER NOT NULL,
  finished_at     INTEGER,
  error           TEXT
);

CREATE INDEX idx_journal_open     ON journal(mapping_id, status);
CREATE INDEX idx_journal_job      ON journal(job_id);
CREATE INDEX idx_plan_actions_seq ON plan_actions(plan_id, seq);
`,

	// 2: cross-process job locks.
	`
-- One writer per mapping. The GUI and the CLI share a database, and two
-- processes applying plans to the same mapping would interleave staging and
-- promotion sequences on the same files.
--
-- The heartbeat is what makes a crashed holder recoverable: a lock whose
-- owner died is released after it goes stale, rather than wedging the mapping
-- until someone deletes a file by hand.
CREATE TABLE job_locks (
  mapping_id   INTEGER PRIMARY KEY,
  job_id       TEXT    NOT NULL,
  pid          INTEGER NOT NULL,
  host         TEXT    NOT NULL,
  acquired_at  INTEGER NOT NULL,
  heartbeat_at INTEGER NOT NULL
);
`,
}
