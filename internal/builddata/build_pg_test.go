package builddata_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestBuildDataIdempotentAndRetry(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	arcDir := filepath.Join(tmp, "arc")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		name := filepath.Join(src, "f"+pad(i)+".dat")
		if err := os.WriteFile(name, []byte("0123456789abcdef"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	dsResult, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "builddata-ds",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 64,
	})
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	if dsResult.ShardCount != 10 {
		t.Fatalf("dataset shards=%d, want 10", dsResult.ShardCount)
	}

	arcResult, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name:              "builddata-arc",
		TargetRoot:        arcDir,
		EC:                "4+2",
		Groups:            1,
		Layout:            "raid3",
		PartitionWidth:    2,
		SeqWidth:          3,
		PartitionCapacity: 1 << 30,
		ShardMaxBytes:     64,
	})
	if err != nil {
		t.Fatalf("create arcset: %v", err)
	}
	arcID := int64(arcResult.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID:  arcID,
		DatasetDB: dsResult.SQLitePath,
	}); err != nil {
		t.Fatalf("append: %v", err)
	}

	n, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: arcID})
	if err != nil {
		t.Fatalf("BuildData: %v", err)
	}
	if n != 10 {
		t.Fatalf("built=%d, want 10", n)
	}
	store := arcset.NewPGStore(pool)
	rows, err := store.ListShards(ctx, arcID)
	if err != nil || len(rows) != 10 {
		t.Fatalf("shard rows=%d err=%v", len(rows), err)
	}

	n, err = builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: arcID})
	if err != nil {
		t.Fatalf("second BuildData: %v", err)
	}
	if n != 0 {
		t.Fatalf("second BuildData built=%d, want 0", n)
	}
	rows, _ = store.ListShards(ctx, arcID)
	if len(rows) != 10 {
		t.Fatalf("second BuildData changed rows=%d", len(rows))
	}

	// Simulate a crash after the PG row committed: delete one DATA row; the
	// retry must restore the placement from the dataset replica.
	var lost *arcset.ShardRow
	for _, row := range rows {
		if row.Type == "DATA" {
			lost = row
			break
		}
	}
	if lost == nil {
		t.Fatal("no DATA row")
	}
	lostPath := lost.FilePath
	lostSum := *lost.Checksum
	if err := store.DeleteShard(ctx, lost.ID); err != nil {
		t.Fatal(err)
	}
	n, err = builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: arcID})
	if err != nil {
		t.Fatalf("retry BuildData: %v", err)
	}
	if n != 1 {
		t.Fatalf("retry built=%d, want 1", n)
	}
	restored, err := store.FindShardByPath(ctx, arcID, lostPath)
	if err != nil || restored == nil {
		t.Fatalf("restored row: %+v err=%v", restored, err)
	}
	replicas, err := store.ListShardReplicas(ctx, restored.ID)
	if err != nil || len(replicas) == 0 {
		t.Fatalf("restored replicas: %+v err=%v", replicas, err)
	}
	r := replicas[0]
	root := r.Root
	if root == "" {
		root = arcDir
	}
	rel := r.RelPath
	if rel == "" {
		rel = restored.FilePath
	}
	sum, err := ec.ChecksumFile(filepath.Join(root, rel))
	if err != nil || sum != lostSum {
		t.Fatalf("restored checksum=%s err=%v, want %s", sum, err, lostSum)
	}
	rows, _ = store.ListShards(ctx, arcID)
	if len(rows) != 10 {
		t.Fatalf("retry rows=%d, want 10", len(rows))
	}
}

func TestImportShardOutOfOrder(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newBuildDataset(t, tmp, "ooo-ds", 4, 100)

	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "ooo-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	appended, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int{0, 1, 3, 2} {
		n, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, seq)
		if err != nil {
			t.Fatalf("import seq %d: %v", seq, err)
		}
		if n != 1 {
			t.Fatalf("import seq %d: n=%d, want 1", seq, n)
		}
	}
	store := arcset.NewPGStore(pool)
	for seq, wantPos := range map[int]int{0: 0, 1: 1, 2: 2, 3: 3} {
		row, err := store.FindDataShard(ctx, id, appended.Relation.DatasetRef, seq)
		if err != nil || row == nil {
			t.Fatalf("find seq %d: %+v err=%v", seq, row, err)
		}
		if row.Pos == nil || *row.Pos != wantPos {
			t.Fatalf("seq %d pos=%v, want %d", seq, row.Pos, wantPos)
		}
	}
	if n, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, 2); err != nil || n != 0 {
		t.Fatalf("duplicate import: n=%d err=%v", n, err)
	}
	row, err := store.FindDataShard(ctx, id, appended.Relation.DatasetRef, 2)
	if err != nil || row == nil {
		t.Fatalf("find seq 2: %+v err=%v", row, err)
	}
	if err := store.DeleteShardReplicas(ctx, row.ID); err != nil {
		t.Fatalf("delete replicas: %v", err)
	}
	if n, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, 2); err != nil || n != 0 {
		t.Fatalf("idempotent import: n=%d err=%v", n, err)
	}
	replicas, err := store.ListShardReplicas(ctx, row.ID)
	if err != nil || len(replicas) != 1 {
		t.Fatalf("replicas after idempotent import: %+v err=%v", replicas, err)
	}
	if _, err := arcsetops.Complete(ctx, pool, id); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

func TestImportDatasetRequiresPackedShards(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(filepath.Join(src, "f"+pad(i)+".dat"), make([]byte, 100), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "planned-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "planned-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	im, err := builddata.NewImporter(ctx, pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := im.ImportDataset(ctx, ds.Dataset.UID); err == nil ||
		!strings.Contains(err.Error(), "want packed") {
		t.Fatalf("planned dataset import err=%v", err)
	}
}

func TestImportShardRejectsOversize(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newBuildDataset(t, tmp, "oversize-ds", 2, 100)

	if err := os.Chmod(ds.SQLitePath, 0644); err != nil {
		t.Fatal(err)
	}
	dsDB, err := db.OpenDatasetSQLite(ds.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dsDB.Exec(`UPDATE t_shard SET file_size = 101 WHERE seq = 0`); err != nil {
		t.Fatal(err)
	}
	dsDB.Close()

	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "oversize-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, 0); err == nil ||
		!strings.Contains(err.Error(), "exceeds shard_max_bytes") {
		t.Fatalf("oversize import err=%v", err)
	}
}

func TestImportShardUsesAppendOrderBase(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	dsA := newBuildDataset(t, tmp, "base-a", 2, 100)
	dsB := newBuildDataset(t, tmp, "base-b", 2, 100)

	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "base-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	relA, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: dsA.SQLitePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	relB, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: dsB.SQLitePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Import B before A; positions must still use A.shard_count as B's base.
	for _, item := range []struct {
		uid string
		seq int
	}{{dsB.Dataset.UID, 1}, {dsB.Dataset.UID, 0}, {dsA.Dataset.UID, 1}, {dsA.Dataset.UID, 0}} {
		if _, err := builddata.ImportShard(ctx, pool, id, item.uid, item.seq); err != nil {
			t.Fatalf("import %s/%d: %v", item.uid, item.seq, err)
		}
	}
	store := arcset.NewPGStore(pool)
	checks := []struct {
		ref  int64
		seq  int
		want int
	}{
		{relA.Relation.DatasetRef, 0, 0},
		{relA.Relation.DatasetRef, 1, 1},
		{relB.Relation.DatasetRef, 0, 2},
		{relB.Relation.DatasetRef, 1, 3},
	}
	for _, c := range checks {
		row, err := store.FindDataShard(ctx, id, c.ref, c.seq)
		if err != nil || row == nil || row.Pos == nil || *row.Pos != c.want {
			t.Fatalf("ref=%d seq=%d row=%+v err=%v, want pos %d", c.ref, c.seq, row, err, c.want)
		}
	}
}

func TestImportShardReplacesPadAndInvalidatesEC(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newBuildDataset(t, tmp, "pad-ds", 4, 100)

	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "pad-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4+2", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	appended, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int{0, 1, 3} {
		if _, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, seq); err != nil {
			t.Fatal(err)
		}
	}
	padRes, err := ecbuild.Pad(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	padDir := filepath.Join(tmp, "pad")
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, padDir); err != nil {
		t.Fatal(err)
	}
	ecRes, err := ecbuild.EC(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	ecDir := filepath.Join(tmp, "ec")
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, ecDir); err != nil {
		t.Fatal(err)
	}

	if _, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, 2); err != nil {
		t.Fatal(err)
	}
	store := arcset.NewPGStore(pool)
	row, err := store.FindDataShard(ctx, id, appended.Relation.DatasetRef, 2)
	if err != nil || row == nil {
		t.Fatalf("find seq2: %+v err=%v", row, err)
	}
	if row.Pos == nil || *row.Pos != 2 {
		t.Fatalf("seq2 pos=%v, want 2", row.Pos)
	}
	st, err := store.FindStripe(ctx, id, 0, 0)
	if err != nil || st == nil {
		t.Fatalf("find stripe: %+v err=%v", st, err)
	}
	if st.ECCount != 0 || st.ECState != "stale" {
		t.Fatalf("stripe after PAD replacement: ec_count=%d ec_state=%s", st.ECCount, st.ECState)
	}
}

func newBuildDataset(t *testing.T, tmp, name string, files int, shardMax int64) *datasetops.CreateResult {
	t.Helper()
	src := filepath.Join(tmp, "src-"+name)
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < files; i++ {
		name := filepath.Join(src, "f"+pad(i)+".dat")
		if err := os.WriteFile(name, make([]byte, shardMax), 0644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: name, DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards-"+name), Format: "bin",
		ShardMaxBytes: shardMax,
	})
	if err != nil {
		t.Fatalf("create dataset %s: %v", name, err)
	}
	if res.ShardCount != files {
		t.Fatalf("dataset %s shards=%d, want %d", name, res.ShardCount, files)
	}
	return res
}

func pad(n int) string {
	const digits = "0123456789"
	return string([]byte{digits[n/10%10], digits[n%10]})
}
