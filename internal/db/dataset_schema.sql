-- Per-dataset SQLite schema.
-- Keep in sync with build/sqlite/dataset_schema.sql.
-- One file per dataset: <dataset_uid>.db
-- Contains dataset/file/segment/DATA-shard metadata. No arcset tables.

PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS t_dataset (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  uid TEXT NOT NULL UNIQUE,
  name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'building'
    CHECK (status IN ('building','built')),
  metadata JSON NOT NULL DEFAULT '{}',
  current_path TEXT,
  comment TEXT
);

CREATE TABLE IF NOT EXISTS t_file (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  file_path TEXT NOT NULL,
  file_size BIGINT,
  metadata JSON,
  sha256 TEXT,
  dataset INTEGER NOT NULL REFERENCES t_dataset(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_t_file__dataset ON t_file(dataset);

CREATE TABLE IF NOT EXISTS t_shard (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  dataset INTEGER NOT NULL REFERENCES t_dataset(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  type TEXT NOT NULL DEFAULT 'DATA' CHECK (type = 'DATA'),
  logical_path TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'planned'
    CHECK (state IN ('planned','packing','packed','failed')),
  file_size INTEGER,
  sha256 TEXT,
  metadata JSON,
  last_check DATETIME,
  UNIQUE (dataset, seq)
);
CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_logical
  ON t_shard(dataset, logical_path);
CREATE INDEX IF NOT EXISTS idx_t_shard__dataset ON t_shard(dataset);

CREATE TABLE IF NOT EXISTS t_shard_replica (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  shard INTEGER NOT NULL REFERENCES t_shard(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('global','node','object','offline')),
  node_ip TEXT,
  root TEXT NOT NULL DEFAULT '',
  rel_path TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'online'
    CHECK (state IN ('online','offline','staging')),
  priority INTEGER NOT NULL DEFAULT 0,
  metadata JSON NOT NULL DEFAULT '{}',
  last_check DATETIME,
  CHECK (kind <> 'node' OR node_ip IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_replica_key
  ON t_shard_replica(shard, kind, COALESCE(node_ip, ''), root, rel_path);
CREATE INDEX IF NOT EXISTS ix_t_shard_replica_shard
  ON t_shard_replica(shard, priority);
CREATE INDEX IF NOT EXISTS ix_t_shard_replica_kind_root
  ON t_shard_replica(kind, root);

CREATE TABLE IF NOT EXISTS t_segment (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  offset BIGINT,
  size BIGINT,
  csize BIGINT,
  shard INTEGER NOT NULL REFERENCES t_shard(id) ON DELETE CASCADE,
  file INTEGER NOT NULL REFERENCES t_file(id) ON DELETE CASCADE,
  file_offset BIGINT,
  file_size BIGINT
);
CREATE INDEX IF NOT EXISTS idx_t_segment__file ON t_segment(file);
CREATE INDEX IF NOT EXISTS idx_t_segment__shard ON t_segment(shard);
