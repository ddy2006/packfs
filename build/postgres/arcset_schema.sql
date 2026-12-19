-- Global PostgreSQL schema for arcset metadata.
-- dataset-level metadata lives in per-dataset SQLite files.
-- No cross-database foreign keys; dataset_uid + seq is the logical link.

CREATE TABLE IF NOT EXISTS t_dataset_ref (
  id BIGSERIAL PRIMARY KEY,
  uid UUID NOT NULL UNIQUE,
  name TEXT NOT NULL,
  sqlite_path TEXT NOT NULL UNIQUE,
  status TEXT NOT NULL DEFAULT 'building'
    CHECK (status IN ('building','built')),
  format TEXT NOT NULL DEFAULT '',
  compress TEXT NOT NULL DEFAULT '',
  shard_max_bytes BIGINT NOT NULL DEFAULT 0,
  num_files BIGINT NOT NULL DEFAULT 0,
  total_bytes BIGINT NOT NULL DEFAULT 0,
  shard_count INTEGER NOT NULL DEFAULT 0,
  shard_bytes BIGINT NOT NULL DEFAULT 0,
  metadata JSONB NOT NULL DEFAULT '{}',
  create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
  build_completed_at TIMESTAMPTZ,
  last_access_at TIMESTAMPTZ,
  comment TEXT
);

CREATE INDEX IF NOT EXISTS idx_t_dataset_ref_status ON t_dataset_ref(status);
CREATE INDEX IF NOT EXISTS idx_t_dataset_ref_name ON t_dataset_ref(name);
CREATE INDEX IF NOT EXISTS idx_t_dataset_ref_create_time ON t_dataset_ref(create_time);
CREATE INDEX IF NOT EXISTS idx_t_dataset_ref_last_access_at ON t_dataset_ref(last_access_at);

-- Dataset-level shard summary used for search/listing without opening
-- dataset.db. Arcset placement (DATA/EC/PAD stripe slots) remains in t_shard.
CREATE TABLE IF NOT EXISTS t_dataset_shard_summary (
  dataset_ref BIGINT NOT NULL REFERENCES t_dataset_ref(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL CHECK (seq >= 0),
  logical_path TEXT NOT NULL,
  file_size BIGINT NOT NULL DEFAULT 0,
  checksum TEXT NOT NULL DEFAULT '',
  state TEXT NOT NULL DEFAULT 'planned'
    CHECK (state IN ('planned','packed')),
  PRIMARY KEY (dataset_ref, seq),
  UNIQUE (dataset_ref, logical_path)
);

CREATE INDEX IF NOT EXISTS idx_t_dataset_shard_summary_state
  ON t_dataset_shard_summary(state);

CREATE TABLE IF NOT EXISTS t_arcset (
  id BIGSERIAL PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  label TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  status TEXT NOT NULL DEFAULT 'building'
    CHECK (status IN ('building','completed')),
  health TEXT NOT NULL DEFAULT 'ok'
    CHECK (health IN ('ok','degraded','failed')),
  current_path TEXT,
  last_check TIMESTAMPTZ,
  comment TEXT
);

CREATE INDEX IF NOT EXISTS idx_t_arcset_status ON t_arcset(status);
CREATE INDEX IF NOT EXISTS idx_t_arcset_health ON t_arcset(health);

CREATE TABLE IF NOT EXISTS r_arcset_dataset_ref (
  id BIGSERIAL PRIMARY KEY,
  arcset BIGINT NOT NULL REFERENCES t_arcset(id) ON DELETE CASCADE,
  dataset_ref BIGINT NOT NULL REFERENCES t_dataset_ref(id) ON DELETE CASCADE,
  dataset_key TEXT NOT NULL,
  append_order INTEGER NOT NULL,
  UNIQUE (dataset_ref),
  UNIQUE (arcset, dataset_key),
  UNIQUE (arcset, append_order)
);

CREATE INDEX IF NOT EXISTS idx_r_arcset_dataset_ref__dataset_ref
  ON r_arcset_dataset_ref(dataset_ref);

CREATE TABLE IF NOT EXISTS t_stripe (
  id BIGSERIAL PRIMARY KEY,
  arcset BIGINT NOT NULL REFERENCES t_arcset(id) ON DELETE CASCADE,
  group_no INTEGER NOT NULL,
  stripe_seq INTEGER NOT NULL,
  padded_size BIGINT NOT NULL DEFAULT 0,
  ec_state TEXT NOT NULL DEFAULT 'none'
    CHECK (ec_state IN ('none','pending','ready','stale')),
  metadata JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (arcset, group_no, stripe_seq)
);

CREATE INDEX IF NOT EXISTS idx_t_stripe_arcset ON t_stripe(arcset);
CREATE INDEX IF NOT EXISTS idx_t_stripe_ec_state ON t_stripe(arcset, ec_state);

CREATE TABLE IF NOT EXISTS t_shard (
  id BIGSERIAL PRIMARY KEY,
  stripe BIGINT NOT NULL REFERENCES t_stripe(id) ON DELETE CASCADE,
  dataset_ref BIGINT REFERENCES t_dataset_ref(id) ON DELETE CASCADE,
  dataset_key TEXT,
  seq INTEGER,                 -- DATA 的 dataset 内序号；EC/PAD 为空
  type TEXT NOT NULL CHECK (type IN ('DATA','EC','PAD')),
  logical_path TEXT NOT NULL,  -- 规范相对路径 <partition>/<logical_name>
  file_size BIGINT NOT NULL DEFAULT 0,
  checksum TEXT,
  metadata JSONB NOT NULL DEFAULT '{}',
  partition INTEGER NOT NULL,
  pos INTEGER NOT NULL CHECK (pos >= 0),
  last_check TIMESTAMPTZ,
  CHECK (
    (type = 'DATA' AND dataset_ref IS NOT NULL
       AND dataset_key IS NOT NULL AND seq IS NOT NULL) OR
    (type IN ('EC','PAD') AND dataset_ref IS NULL
       AND dataset_key IS NULL AND seq IS NULL)
  )
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_stripe_pos
  ON t_shard(stripe, pos);
CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_stripe_logical
  ON t_shard(stripe, logical_path);
CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_data_seq
  ON t_shard(dataset_ref, seq) WHERE type = 'DATA';
CREATE INDEX IF NOT EXISTS idx_t_shard_stripe ON t_shard(stripe);
CREATE INDEX IF NOT EXISTS idx_t_shard_dataset_ref ON t_shard(dataset_ref);
CREATE INDEX IF NOT EXISTS idx_t_shard_partition ON t_shard(partition);

CREATE OR REPLACE VIEW v_stripe AS
SELECT s.id, s.arcset, s.group_no, s.stripe_seq, s.padded_size, s.ec_state,
       count(sh.id) FILTER (WHERE sh.type = 'DATA') AS data_count,
       count(sh.id) FILTER (WHERE sh.type = 'EC')   AS ec_count,
       count(sh.id) FILTER (WHERE sh.type = 'PAD')  AS pad_count,
       min(sh.pos) AS min_pos,
       max(sh.pos) AS max_pos
FROM t_stripe s
LEFT JOIN t_shard sh ON sh.stripe = s.id
GROUP BY s.id, s.arcset, s.group_no, s.stripe_seq, s.padded_size, s.ec_state;

CREATE TABLE IF NOT EXISTS t_shard_replica (
  id BIGSERIAL PRIMARY KEY,
  shard BIGINT NOT NULL REFERENCES t_shard(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('global','node','object')),
  node_ip TEXT,                  -- node 类型使用
  root TEXT NOT NULL DEFAULT '', -- global 目录 / node 绝对路径 / 对象存储池名
  rel_path TEXT NOT NULL DEFAULT '', -- 空=与 logical_path 相同；非空=相对根的物理路径 / 对象 key
  state TEXT NOT NULL DEFAULT 'online'
    CHECK (state IN ('online','offline','staging')),
  priority INTEGER NOT NULL DEFAULT 0,  -- 数值小优先
  metadata JSONB NOT NULL DEFAULT '{}',
  last_check TIMESTAMPTZ,
  CHECK (kind <> 'node' OR node_ip IS NOT NULL)
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_t_shard_replica_key
  ON t_shard_replica(shard, kind, COALESCE(node_ip, ''), root, rel_path);
CREATE INDEX IF NOT EXISTS ix_t_shard_replica_shard
  ON t_shard_replica(shard, priority);
CREATE INDEX IF NOT EXISTS ix_t_shard_replica_kind_root
  ON t_shard_replica(kind, root);

-- Deprecated: mounts are tracked by the local OS mount table, not PG.
CREATE TABLE IF NOT EXISTS t_fs_mount (
  id BIGSERIAL PRIMARY KEY,
  mount_point TEXT NOT NULL UNIQUE,
  type TEXT NOT NULL CHECK (type IN ('dataset','arcset')),
  dataset_uid UUID,
  arcset BIGINT REFERENCES t_arcset(id) ON DELETE CASCADE,
  create_time TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (
    (type = 'dataset' AND dataset_uid IS NOT NULL AND arcset IS NULL) OR
    (type = 'arcset'  AND arcset IS NOT NULL AND dataset_uid IS NULL)
  )
);

CREATE INDEX IF NOT EXISTS idx_t_fs_mount__dataset_uid ON t_fs_mount(dataset_uid);
CREATE INDEX IF NOT EXISTS idx_t_fs_mount__arcset ON t_fs_mount(arcset);

-- Schema versioning. This file is the version 1 baseline; later changes live in
-- internal/db/postgres_migrations and are applied by `packfs db migrate`.
CREATE TABLE IF NOT EXISTS schema_migrations (
  version BIGINT PRIMARY KEY,
  name TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

INSERT INTO schema_migrations (version, name)
VALUES (1, '0001_initial.sql')
ON CONFLICT (version) DO NOTHING;
