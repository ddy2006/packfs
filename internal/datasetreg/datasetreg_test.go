package datasetreg_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestDatasetLifecycleRegistrationAndCustomSQLiteTables(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.dat", "b.dat", "c.dat"} {
		if err := os.WriteFile(filepath.Join(src, name), bytes.Repeat([]byte("x"), 10), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(shardDir, 0755); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "reg-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 10, Pool: pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	uid := res.Dataset.UID

	var status, format, compress string
	var numFiles, totalBytes, shardCount, shardBytes int64
	var createTime *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT status, format, compress, num_files, total_bytes, shard_count,
		        shard_bytes, create_time
		 FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(
		&status, &format, &compress, &numFiles, &totalBytes, &shardCount,
		&shardBytes, &createTime); err != nil {
		t.Fatalf("query dataset_ref: %v", err)
	}
	if status != "building" || format != "bin" || compress != "" ||
		numFiles != 3 || totalBytes != 30 || shardCount != 3 || shardBytes != 0 ||
		createTime == nil {
		t.Fatalf("unexpected summary: status=%s format=%s compress=%s files=%d bytes=%d shards=%d shard_bytes=%d create=%v",
			status, format, compress, numFiles, totalBytes, shardCount, shardBytes, createTime)
	}
	var planned int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_dataset_shard_summary s
		 JOIN t_dataset_ref d ON d.id = s.dataset_ref
		 WHERE d.uid = $1::uuid AND s.state = 'planned'`, uid).Scan(&planned); err != nil {
		t.Fatal(err)
	}
	if planned != res.ShardCount {
		t.Fatalf("planned summary rows=%d, want %d", planned, res.ShardCount)
	}

	// Application-defined extension table and metadata summary must survive
	// mark-built/freeze and be synced to PG metadata.
	dsDB, err := db.OpenDatasetSQLite(res.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dsDB.ExecContext(ctx,
		`CREATE TABLE app_tile_index (tile TEXT PRIMARY KEY, seq INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dsDB.ExecContext(ctx,
		`INSERT INTO app_tile_index (tile, seq) VALUES ('t1', 0)`); err != nil {
		t.Fatal(err)
	}
	dsStore := dataset.NewDatasetStore(dsDB)
	all, err := dsStore.Find(ctx, dataset.Filter{})
	if err != nil || len(all) != 1 {
		t.Fatalf("find dataset: %v len=%d", err, len(all))
	}
	meta := all[0].Metadata
	meta["extensions"] = map[string]any{
		"custom_indexes": []any{map[string]any{
			"name":              "by_tile",
			"purpose":           "locate shard by tile",
			"searchable_fields": []any{"tile"},
			"summary":           "tile -> seq",
		}},
	}
	if err := dsStore.UpdateMetadata(ctx, all[0].ID, meta); err != nil {
		t.Fatal(err)
	}
	dsDB.Close()

	shards, err := datasetops.ListShards(ctx, res.SQLitePath, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, sh := range shards {
		data := bytes.Repeat([]byte("x"), 10)
		if err := os.WriteFile(filepath.Join(shardDir, sh.FilePath), data, 0644); err != nil {
			t.Fatal(err)
		}
		metaDir := filepath.Join(tmp, "meta", fmt.Sprintf("%d", sh.Seq))
		if err := shardmeta.WriteDataset(metaDir, shardmeta.ShardRecord{
			DatasetUID: uid, DatasetSeq: sh.Seq, Type: "DATA",
			LogicalPath: sh.FilePath, FileSize: int64(len(data)),
		}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := datasetops.ImportShardWithOptions(ctx, res.SQLitePath, metaDir,
			datasetops.ImportOptions{Pool: pool}); err != nil {
			t.Fatalf("import seq %d: %v", sh.Seq, err)
		}
	}

	var packed, totalSize int64
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*), COALESCE(SUM(file_size), 0)
		 FROM t_dataset_shard_summary s
		 JOIN t_dataset_ref d ON d.id = s.dataset_ref
		 WHERE d.uid = $1::uuid AND s.state = 'packed'`, uid).Scan(&packed, &totalSize); err != nil {
		t.Fatal(err)
	}
	if packed != int64(res.ShardCount) || totalSize != 30 {
		t.Fatalf("packed summary rows=%d bytes=%d, want %d/30", packed, totalSize, res.ShardCount)
	}
	if err := pool.QueryRow(ctx,
		`SELECT shard_bytes FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(&shardBytes); err != nil {
		t.Fatal(err)
	}
	if shardBytes != 30 {
		t.Fatalf("shard_bytes=%d, want 30", shardBytes)
	}

	if _, _, err := datasetops.MarkBuiltWithOptions(ctx, res.SQLitePath,
		datasetops.MarkBuiltOptions{Pool: pool}); err != nil {
		t.Fatalf("mark built: %v", err)
	}
	var builtAt *time.Time
	var indexName string
	if err := pool.QueryRow(ctx,
		`SELECT status, build_completed_at, metadata->'extensions'->'custom_indexes'->0->>'name'
		 FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(
		&status, &builtAt, &indexName); err != nil {
		t.Fatalf("query built summary: %v", err)
	}
	if status != "built" || builtAt == nil || indexName != "by_tile" {
		t.Fatalf("built summary: status=%s builtAt=%v index=%q", status, builtAt, indexName)
	}

	// Frozen dataset SQLite still contains the application table and metadata.
	builtDB, err := db.OpenDatasetSQLite(res.SQLitePath, true)
	if err != nil {
		t.Fatalf("open frozen dataset: %v", err)
	}
	defer builtDB.Close()
	var seq int
	if err := builtDB.QueryRowContext(ctx,
		`SELECT seq FROM app_tile_index WHERE tile = 't1'`).Scan(&seq); err != nil {
		t.Fatalf("query app table after freeze: %v", err)
	}
	if seq != 0 {
		t.Fatalf("app table seq=%d, want 0", seq)
	}
}

func TestAppendReusesRegistrationAndImportBackfillsSummary(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), bytes.Repeat([]byte("x"), 10), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "append-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 10, Pool: pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	uid := res.Dataset.UID
	var beforeID int64
	if err := pool.QueryRow(ctx,
		`SELECT id FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(&beforeID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE t_dataset_ref SET metadata = metadata || '{"project_id":"p1"}'::jsonb
		 WHERE id = $1`, beforeID); err != nil {
		t.Fatal(err)
	}
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "append-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	arcID := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: arcID, DatasetDB: res.SQLitePath,
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	var afterID int64
	var refCount int
	var projectID, format string
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(&refCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx,
		`SELECT id, metadata->>'project_id', format
		 FROM t_dataset_ref WHERE uid = $1::uuid`, uid).Scan(
		&afterID, &projectID, &format); err != nil {
		t.Fatal(err)
	}
	if refCount != 1 || afterID != beforeID || projectID != "p1" || format != "bin" {
		t.Fatalf("append changed registration: count=%d id=%d/%d project=%q format=%q",
			refCount, beforeID, afterID, projectID, format)
	}

	// Simulate a legacy relation whose dataset summary rows and metadata
	// shard_count are missing; import-data-shard must backfill them.
	if _, err := pool.Exec(ctx,
		`DELETE FROM t_dataset_shard_summary WHERE dataset_ref = $1`, beforeID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE t_dataset_ref SET metadata = metadata - 'shard_count' WHERE id = $1`, beforeID); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.ImportShard(ctx, pool, arcID, uid, 0); err != nil {
		t.Fatalf("import-data-shard backfill: %v", err)
	}
	var backfilled int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_dataset_shard_summary WHERE dataset_ref = $1`, beforeID).Scan(&backfilled); err != nil {
		t.Fatal(err)
	}
	if backfilled != res.ShardCount {
		t.Fatalf("backfilled summary rows=%d, want %d", backfilled, res.ShardCount)
	}
	var arcsetShards int
	if err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_shard sh JOIN t_stripe st ON st.id = sh.stripe
		 WHERE st.arcset = $1 AND sh.type = 'DATA'`, arcID).Scan(&arcsetShards); err != nil {
		t.Fatal(err)
	}
	if arcsetShards != 1 {
		t.Fatalf("arcset DATA shards=%d, want 1", arcsetShards)
	}
}

func TestTouchAccessMonotonicAndAutoRegister(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "touch-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 10, Pool: pool,
	})
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	t0 := t1.Add(-time.Hour)
	t2 := t1.Add(time.Hour)
	for _, at := range []time.Time{t1, t0, t2} {
		found, err := datasetreg.TouchAccess(ctx, pool, res.Dataset.UID, at)
		if err != nil || !found {
			t.Fatalf("TouchAccess(%v): found=%t err=%v", at, found, err)
		}
		var got time.Time
		if err := pool.QueryRow(ctx,
			`SELECT last_access_at FROM t_dataset_ref WHERE uid = $1::uuid`,
			res.Dataset.UID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		want := t1
		if at.After(t1) {
			want = at
		}
		if !got.Equal(want) {
			t.Fatalf("last_access_at=%v, want %v", got, want)
		}
	}

	// An unregistered dataset is registered on first access update.
	unregDir := filepath.Join(tmp, "unreg")
	if err := os.MkdirAll(unregDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unregDir, "b.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	unreg, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: unregDir, Name: "unreg-ds", DBDir: filepath.Join(tmp, "db2"),
		TargetRoot: filepath.Join(tmp, "shards2"), Format: "bin", ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	t3 := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	uid, err := datasetreg.TouchAccessForSQLite(ctx, pool, unreg.SQLitePath, t3)
	if err != nil || uid != unreg.Dataset.UID {
		t.Fatalf("TouchAccessForSQLite: uid=%q err=%v", uid, err)
	}
	var got time.Time
	var summaryRows int
	if err := pool.QueryRow(ctx,
		`SELECT r.last_access_at, (SELECT COUNT(*) FROM t_dataset_shard_summary s WHERE s.dataset_ref = r.id)
		 FROM t_dataset_ref r WHERE r.uid = $1::uuid`, uid).Scan(&got, &summaryRows); err != nil {
		t.Fatal(err)
	}
	if !got.Equal(t3) || summaryRows != unreg.ShardCount {
		t.Fatalf("auto-register touch: at=%v rows=%d", got, summaryRows)
	}
}

func TestSyncHistoricalDataset(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "history-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := datasetreg.Sync(ctx, pool, res.SQLitePath)
	if err != nil {
		t.Fatalf("sync historical: %v", err)
	}
	if summary.Status != "built" || summary.ShardCount != res.ShardCount {
		t.Fatalf("summary=%+v", summary)
	}
	var builtAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT build_completed_at FROM t_dataset_ref WHERE uid = $1::uuid`,
		res.Dataset.UID).Scan(&builtAt); err != nil {
		t.Fatal(err)
	}
	if builtAt == nil {
		t.Fatal("historical built dataset should have build_completed_at from metadata")
	}
}
