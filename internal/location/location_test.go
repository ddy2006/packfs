package location_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shard"
)

func writeSource(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDatasetFindsPackedShard(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	writeSource(t, src)
	res, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: "loc-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	shards, err := location.ResolveDataset(context.Background(), res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || !shards[0].Available() {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	if shards[0].Replicas[0].Path != filepath.Join(shardDir, "0000.bin") {
		t.Fatalf("unexpected path: %s", shards[0].Replicas[0].Path)
	}
}

func TestResolveDatasetBuildStageReplicas(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	objectDir := filepath.Join(tmp, "objects")
	writeSource(t, src)
	res, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-build-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Dataset.Status != "building" {
		t.Fatalf("status=%s, want building", res.Dataset.Status)
	}
	planned, err := datasetops.ListShards(ctx, res.SQLitePath, "")
	if err != nil || len(planned) != 1 {
		t.Fatalf("list shards: len=%d err=%v", len(planned), err)
	}
	sh := planned[0]
	if err := os.MkdirAll(objectDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objectDir, sh.FilePath), []byte("object copy"), 0644); err != nil {
		t.Fatal(err)
	}

	dsDB, err := db.OpenDatasetSQLite(res.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	shardStore := shard.NewDatasetStore(dsDB)
	for _, rep := range []*shard.Replica{
		{ShardID: sh.ID, Kind: "node", NodeIP: "203.0.113.1", Root: "/remote", RelPath: sh.FilePath, State: "online", Priority: 0},
		{ShardID: sh.ID, Kind: "object", Root: objectDir, RelPath: sh.FilePath, State: "online", Priority: 1},
	} {
		if err := shardStore.UpsertReplica(ctx, rep); err != nil {
			dsDB.Close()
			t.Fatal(err)
		}
	}
	dsDB.Close()

	shards, err := location.ResolveDataset(ctx, res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || !shards[0].Available() {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	var sawNode, sawObject bool
	for _, r := range shards[0].Replicas {
		switch r.Kind {
		case "node":
			sawNode = true
			if r.Available || !strings.HasPrefix(r.Reason, "NEED_STAGE") {
				t.Errorf("node replica should be NEED_STAGE: %+v", r)
			}
		case "object":
			sawObject = true
			if !r.Available || r.Path != filepath.Join(objectDir, sh.FilePath) {
				t.Errorf("object replica should be available: %+v", r)
			}
		}
	}
	if !sawNode || !sawObject {
		t.Fatalf("missing expected replicas: %+v", shards[0].Replicas)
	}
}

func TestResolveDatasetIgnoresFrozenReplicas(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	altDir := filepath.Join(tmp, "alt")
	writeSource(t, src)
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-frozen-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(shardDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("read shards: len=%d err=%v", len(entries), err)
	}
	shardName := entries[0].Name()
	if err := os.MkdirAll(altDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(altDir, shardName), []byte("stale copy"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(res.SQLitePath, 0644); err != nil {
		t.Fatal(err)
	}
	dsDB, err := db.OpenDatasetSQLite(res.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := dataset.NewDatasetStore(dsDB).FindByID(ctx, 1)
	if err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	sh, err := shard.NewDatasetStore(dsDB).FindBySeq(ctx, ds.ID, 0)
	if err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	if err := shard.NewDatasetStore(dsDB).UpsertReplica(ctx, &shard.Replica{
		ShardID: sh.ID, Kind: "global", Root: altDir, RelPath: shardName, State: "online",
	}); err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	dsDB.Close()

	shards, err := location.ResolveDataset(ctx, res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || !shards[0].Available() {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	if got := shards[0].Replicas[0].Path; got != filepath.Join(shardDir, shardName) {
		t.Fatalf("frozen replica should be ignored; got path %s", got)
	}
}

func TestResolveDatasetObjectCanonicalFallback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	objectDir := filepath.Join(tmp, "objects")
	writeSource(t, src)
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-object-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, ObjectRoot: objectDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(shardDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("read shards: len=%d err=%v", len(entries), err)
	}
	shardName := entries[0].Name()
	data, err := os.ReadFile(filepath.Join(shardDir, shardName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(objectDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(objectDir, shardName), data, 0644); err != nil {
		t.Fatal(err)
	}

	// Global file wins when both canonical locations exist.
	shards, err := location.ResolveDataset(ctx, res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, ok := availableReplica(shards[0])
	if !ok || rep.Kind != "global" || rep.Path != filepath.Join(shardDir, shardName) {
		t.Fatalf("global canonical path should win: %+v", shards[0].Replicas)
	}

	if err := os.Remove(filepath.Join(shardDir, shardName)); err != nil {
		t.Fatal(err)
	}
	shards, err = location.ResolveDataset(ctx, res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep, ok = availableReplica(shards[0])
	if !ok || rep.Kind != "object" || rep.Path != filepath.Join(objectDir, shardName) {
		t.Fatalf("object canonical fallback failed: %+v", shards[0].Replicas)
	}
}

func availableReplica(sh location.ShardPath) (location.ReplicaPath, bool) {
	for _, r := range sh.Replicas {
		if r.Available {
			return r, true
		}
	}
	return location.ReplicaPath{}, false
}

func TestResolveDatasetSynthesizesNeedStage(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	writeSource(t, src)
	res, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-missing-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	shards, err := location.ResolveDataset(ctx, res.SQLitePath, location.Filter{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || shards[0].Available() || len(shards[0].Replicas) == 0 {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	if !strings.HasPrefix(shards[0].Replicas[0].Reason, "NEED_STAGE") {
		t.Fatalf("reason=%q, want NEED_STAGE", shards[0].Replicas[0].Reason)
	}
}

func TestResolveArcsetCanonicalFallbacks(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	arcDir := filepath.Join(tmp, "arc")
	objectDir := filepath.Join(tmp, "objects")
	writeSource(t, src)
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-arc-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, ObjectRoot: objectDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "loc-arc", TargetRoot: arcDir, EC: "4", Groups: 1,
		PartitionCapacity: 1 << 30, ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	arcID := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: arcID, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.ImportShard(ctx, pool, arcID, ds.Dataset.UID, 0); err != nil {
		t.Fatal(err)
	}

	// DATA shard remains in the dataset shard directory; arcset path is absent.
	got, err := location.ResolveArcset(ctx, pool, arcID, location.Filter{Type: "DATA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Available() {
		t.Fatalf("unexpected arcset shards: %+v", got)
	}
	entries, err := os.ReadDir(shardDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("read shards: len=%d err=%v", len(entries), err)
	}
	if want := filepath.Join(shardDir, entries[0].Name()); got[0].Replicas[0].Path != want {
		t.Fatalf("fallback path=%s, want %s", got[0].Replicas[0].Path, want)
	}
	rep, ok := availableReplica(got[0])
	if !ok || rep.Path != filepath.Join(shardDir, entries[0].Name()) {
		t.Fatalf("available fallback=%+v, want shard dir", got[0].Replicas)
	}

	// Move the shard into the dataset object root; arcset falls back to the
	// dataset object canonical location.
	if err := os.MkdirAll(objectDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(shardDir, entries[0].Name()),
		filepath.Join(objectDir, entries[0].Name())); err != nil {
		t.Fatal(err)
	}
	got, err = location.ResolveArcset(ctx, pool, arcID, location.Filter{Type: "DATA"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got[0].Available() {
		t.Fatalf("unexpected object fallback: %+v", got)
	}
	if rep, ok := availableReplica(got[0]); !ok || rep.Kind != "object" {
		t.Fatalf("unexpected object fallback replica: %+v", got[0].Replicas)
	}

	// Explicit replicas are removed by arcset complete.
	store := arcset.NewPGStore(pool)
	row, err := store.FindDataShard(ctx, arcID, got[0].DatasetRef, 0)
	if err != nil || row == nil {
		t.Fatalf("find data shard: %+v err=%v", row, err)
	}
	node := "203.0.113.1"
	if err := store.UpsertShardReplica(ctx, &arcset.ReplicaRow{
		ShardID: row.ID, Kind: "node", NodeIP: &node, Root: "/remote",
		RelPath: row.FilePath, State: "online",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.Complete(ctx, pool, arcID); err != nil {
		t.Fatal(err)
	}
	reps, err := store.ListArcsetReplicas(ctx, arcID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 0 {
		t.Fatalf("arcset complete should clear replicas: %+v", reps)
	}
}
