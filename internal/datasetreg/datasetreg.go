// Package datasetreg registers dataset summaries and dataset-level shard
// summaries in PostgreSQL. Dataset SQLite remains the source of truth; this
// package maintains the searchable PG snapshot updated by lifecycle commands.
package datasetreg

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Summary describes the dataset summary written to PostgreSQL.
type Summary struct {
	DatasetRefID int64
	UID          string
	Status       string
	ShardCount   int
	ShardBytes   int64
}

// Sync registers or refreshes one dataset and all of its shard summary rows
// from dataset SQLite.
func Sync(ctx context.Context, pool *pgxpool.Pool, sqlitePath string) (*Summary, error) {
	if pool == nil {
		return nil, fmt.Errorf("postgres pool is required")
	}
	absPath, err := filepath.Abs(sqlitePath)
	if err != nil {
		return nil, fmt.Errorf("resolve dataset sqlite path: %w", err)
	}
	dsDB, ds, shardStore, err := openSource(ctx, absPath)
	if err != nil {
		return nil, err
	}
	defer dsDB.Close()

	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("list dataset shards: %w", err)
	}
	fileCount, totalBytes, err := fileStats(ctx, dsDB, ds.ID)
	if err != nil {
		return nil, err
	}
	var shardBytes int64
	for _, sh := range shards {
		shardBytes += sh.FileSize
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin dataset register tx: %w", err)
	}
	defer tx.Rollback(ctx)

	refID, err := upsertRef(ctx, tx, ds, absPath, fileCount, totalBytes,
		len(shards), shardBytes)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM t_dataset_shard_summary WHERE dataset_ref = $1`, refID); err != nil {
		return nil, fmt.Errorf("clear dataset shard summary: %w", err)
	}
	for _, sh := range shards {
		state := sh.State
		if state == "" {
			state = "planned"
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO t_dataset_shard_summary
			   (dataset_ref, seq, logical_path, file_size, checksum, state)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			refID, sh.Seq, sh.FilePath, sh.FileSize, sh.Checksum, state); err != nil {
			return nil, fmt.Errorf("insert dataset shard summary seq=%d: %w", sh.Seq, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit dataset register: %w", err)
	}
	return &Summary{
		DatasetRefID: refID,
		UID:          ds.UID,
		Status:       ds.Status,
		ShardCount:   len(shards),
		ShardBytes:   shardBytes,
	}, nil
}

// SyncShard refreshes one dataset shard summary row and the aggregate dataset
// fields after an incremental import-shard update.
func SyncShard(ctx context.Context, pool *pgxpool.Pool, sqlitePath string, seq int) (*Summary, error) {
	if pool == nil {
		return nil, fmt.Errorf("postgres pool is required")
	}
	absPath, err := filepath.Abs(sqlitePath)
	if err != nil {
		return nil, fmt.Errorf("resolve dataset sqlite path: %w", err)
	}
	dsDB, ds, shardStore, err := openSource(ctx, absPath)
	if err != nil {
		return nil, err
	}
	defer dsDB.Close()

	sh, err := shardStore.FindBySeq(ctx, ds.ID, seq)
	if err != nil {
		return nil, fmt.Errorf("find dataset shard seq=%d: %w", seq, err)
	}
	fileCount, totalBytes, err := fileStats(ctx, dsDB, ds.ID)
	if err != nil {
		return nil, err
	}
	shardCount, shardBytes, err := shardStats(ctx, dsDB, ds.ID)
	if err != nil {
		return nil, err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin dataset shard register tx: %w", err)
	}
	defer tx.Rollback(ctx)

	refID, err := upsertRef(ctx, tx, ds, absPath, fileCount, totalBytes,
		int(shardCount), shardBytes)
	if err != nil {
		return nil, err
	}
	state := sh.State
	if state == "" {
		state = "planned"
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO t_dataset_shard_summary
		   (dataset_ref, seq, logical_path, file_size, checksum, state)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (dataset_ref, seq) DO UPDATE SET
		   logical_path = EXCLUDED.logical_path,
		   file_size = EXCLUDED.file_size,
		   checksum = EXCLUDED.checksum,
		   state = EXCLUDED.state`,
		refID, sh.Seq, sh.FilePath, sh.FileSize, sh.Checksum, state); err != nil {
		return nil, fmt.Errorf("upsert dataset shard summary seq=%d: %w", sh.Seq, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit dataset shard register: %w", err)
	}
	return &Summary{
		DatasetRefID: refID,
		UID:          ds.UID,
		Status:       ds.Status,
		ShardCount:   int(shardCount),
		ShardBytes:   shardBytes,
	}, nil
}

// EnsureSummary backfills a missing or stale dataset summary for an existing
// relation. It returns the refreshed summary only when a sync was performed.
func EnsureSummary(ctx context.Context, pool *pgxpool.Pool, uid, sqlitePath string,
	expectedCount int) (*Summary, error) {
	if pool == nil {
		return nil, fmt.Errorf("postgres pool is required")
	}
	if expectedCount > 0 {
		var count int
		err := pool.QueryRow(ctx,
			`SELECT COUNT(*)
			 FROM t_dataset_shard_summary s
			 JOIN t_dataset_ref d ON d.id = s.dataset_ref
			 WHERE d.uid = $1::uuid`, uid).Scan(&count)
		if err == nil && count == expectedCount {
			return nil, nil
		}
	}
	return Sync(ctx, pool, sqlitePath)
}

// TouchAccess updates last_access_at monotonically. It returns false when the
// dataset is not registered.
func TouchAccess(ctx context.Context, pool *pgxpool.Pool, uid string, at time.Time) (bool, error) {
	if pool == nil {
		return false, fmt.Errorf("postgres pool is required")
	}
	if err := dataset.ValidateUID(uid); err != nil {
		return false, err
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	tag, err := pool.Exec(ctx,
		`UPDATE t_dataset_ref
		 SET last_access_at = GREATEST(COALESCE(last_access_at, $2), $2)
		 WHERE uid = $1::uuid`, uid, at)
	if err != nil {
		return false, fmt.Errorf("update dataset last_access_at: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// TouchAccessForSQLite reads the dataset UID from SQLite, updates
// last_access_at, and registers the dataset first if it is not yet present in
// PostgreSQL.
func TouchAccessForSQLite(ctx context.Context, pool *pgxpool.Pool, sqlitePath string,
	at time.Time) (string, error) {
	if pool == nil {
		return "", fmt.Errorf("postgres pool is required")
	}
	absPath, err := filepath.Abs(sqlitePath)
	if err != nil {
		return "", fmt.Errorf("resolve dataset sqlite path: %w", err)
	}
	dsDB, ds, _, err := openSource(ctx, absPath)
	if err != nil {
		return "", err
	}
	uid := ds.UID
	_ = dsDB.Close()

	found, err := TouchAccess(ctx, pool, uid, at)
	if err != nil {
		return uid, err
	}
	if found {
		return uid, nil
	}
	if _, err := Sync(ctx, pool, absPath); err != nil {
		return uid, err
	}
	if _, err := TouchAccess(ctx, pool, uid, at); err != nil {
		return uid, err
	}
	return uid, nil
}

// TouchAccessRefs updates last_access_at for dataset_ref IDs, used by arcset
// scope reads where only dataset_ref is available.
func TouchAccessRefs(ctx context.Context, pool *pgxpool.Pool, refs []int64,
	at time.Time) (int64, error) {
	if pool == nil {
		return 0, fmt.Errorf("postgres pool is required")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	seen := make(map[int64]bool, len(refs))
	var updated int64
	for _, ref := range refs {
		if ref <= 0 || seen[ref] {
			continue
		}
		seen[ref] = true
		tag, err := pool.Exec(ctx,
			`UPDATE t_dataset_ref
			 SET last_access_at = GREATEST(COALESCE(last_access_at, $2), $2)
			 WHERE id = $1`, ref, at)
		if err != nil {
			return updated, fmt.Errorf("update dataset_ref %d last_access_at: %w", ref, err)
		}
		updated += tag.RowsAffected()
	}
	return updated, nil
}

func openSource(ctx context.Context, sqlitePath string) (*sql.DB, *dataset.Dataset, *shard.DatasetStore, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	store := dataset.NewDatasetStore(dsDB)
	all, err := store.Find(ctx, dataset.Filter{})
	if err != nil {
		dsDB.Close()
		return nil, nil, nil, fmt.Errorf("load dataset: %w", err)
	}
	if len(all) == 0 {
		dsDB.Close()
		return nil, nil, nil, fmt.Errorf("dataset sqlite contains no dataset")
	}
	if len(all) > 1 {
		dsDB.Close()
		return nil, nil, nil, fmt.Errorf("dataset sqlite contains %d datasets", len(all))
	}
	return dsDB, all[0], shard.NewDatasetStore(dsDB), nil
}

func fileStats(ctx context.Context, dsDB *sql.DB, datasetID int) (int64, int64, error) {
	var count, total int64
	if err := dsDB.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(COALESCE(file_size, 0)), 0)
		 FROM t_file WHERE dataset = ?`, datasetID).Scan(&count, &total); err != nil {
		return 0, 0, fmt.Errorf("query dataset file stats: %w", err)
	}
	return count, total, nil
}

func shardStats(ctx context.Context, dsDB *sql.DB, datasetID int) (int64, int64, error) {
	var count, total int64
	if err := dsDB.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(COALESCE(file_size, 0)), 0)
		 FROM t_shard WHERE dataset = ?`, datasetID).Scan(&count, &total); err != nil {
		return 0, 0, fmt.Errorf("query dataset shard stats: %w", err)
	}
	return count, total, nil
}

func upsertRef(ctx context.Context, tx pgx.Tx, ds *dataset.Dataset, sqlitePath string,
	fileCount, totalBytes int64, shardCount int, shardBytes int64) (int64, error) {
	meta := make(map[string]any, len(ds.Metadata)+2)
	for k, v := range ds.Metadata {
		meta[k] = v
	}
	meta["shard_count"] = shardCount
	meta["shard_bytes"] = shardBytes
	metadataJSON, err := json.Marshal(meta)
	if err != nil {
		return 0, fmt.Errorf("marshal dataset metadata: %w", err)
	}

	status := ds.Status
	if status == "" {
		status = "building"
	}
	format := metaString(ds.Metadata, "format")
	compress := metaString(ds.Metadata, "compress")
	shardMaxBytes := metaInt64(ds.Metadata, "shard_max_bytes")

	var createArg any
	if t := metaTime(ds.Metadata, "create_time"); t != nil {
		createArg = *t
	}
	var buildArg any
	if t := metaTime(ds.Metadata, "build_completed_at"); t != nil {
		buildArg = *t
	}

	var refID int64
	err = tx.QueryRow(ctx,
		`INSERT INTO t_dataset_ref
		   (uid, name, sqlite_path, status, format, compress, shard_max_bytes,
		    num_files, total_bytes, shard_count, shard_bytes, metadata,
		    create_time, build_completed_at)
		 VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb,
		         COALESCE($13::timestamptz, now()), $14::timestamptz)
		 ON CONFLICT (uid) DO UPDATE SET
		   name = EXCLUDED.name,
		   sqlite_path = EXCLUDED.sqlite_path,
		   status = EXCLUDED.status,
		   format = EXCLUDED.format,
		   compress = EXCLUDED.compress,
		   shard_max_bytes = EXCLUDED.shard_max_bytes,
		   num_files = EXCLUDED.num_files,
		   total_bytes = EXCLUDED.total_bytes,
		   shard_count = EXCLUDED.shard_count,
		   shard_bytes = EXCLUDED.shard_bytes,
		   metadata = t_dataset_ref.metadata || EXCLUDED.metadata,
		   build_completed_at = COALESCE(EXCLUDED.build_completed_at, t_dataset_ref.build_completed_at)
		 RETURNING id`,
		ds.UID, ds.Name, sqlitePath, status, format, compress, shardMaxBytes,
		fileCount, totalBytes, shardCount, shardBytes, string(metadataJSON),
		createArg, buildArg).Scan(&refID)
	if err != nil {
		return 0, fmt.Errorf("upsert dataset_ref: %w", err)
	}
	return refID, nil
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}

func metaTime(m map[string]any, key string) *time.Time {
	s, _ := m[key].(string)
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			utc := t.UTC()
			return &utc
		}
	}
	return nil
}
