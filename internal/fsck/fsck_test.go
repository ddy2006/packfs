package fsck_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/fsck"
	"github.com/ddy2006/packfs/internal/shard"
)

func TestCheckDatasetUsesReplicaPath(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	altDir := filepath.Join(tmp, "alt")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("replica fsck"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsck-replica-ds",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(shardDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("read shard dir: %v", err)
	}
	shardName := entries[0].Name()
	data, err := os.ReadFile(filepath.Join(shardDir, shardName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(altDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(altDir, shardName), data, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(shardDir, shardName)); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(result.SQLitePath, 0644); err != nil {
		t.Fatal(err)
	}
	dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	ds, err := dataset.NewDatasetStore(dsDB).FindByID(ctx, 1)
	if err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	shardStore := shard.NewDatasetStore(dsDB)
	sh, err := shardStore.FindBySeq(ctx, ds.ID, 0)
	if err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	if err := shardStore.UpsertReplica(ctx, &shard.Replica{
		ShardID: sh.ID, Kind: "global", Root: altDir, RelPath: shardName, State: "online",
	}); err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	dsDB.Close()

	report, err := fsck.CheckDataset(ctx, result.SQLitePath, fsck.Options{Checksum: true})
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !report.OK {
		t.Fatalf("replica fallback reported issues: %+v", report.Issues)
	}
}

func TestCheckDatasetHealthyAndMissingShard(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello fsck"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsck-ds",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}

	report, err := fsck.CheckDataset(context.Background(), result.SQLitePath, fsck.Options{})
	if err != nil {
		t.Fatalf("fsck: %v", err)
	}
	if !report.OK || len(report.Issues) != 0 {
		t.Fatalf("healthy dataset reported issues: %+v", report.Issues)
	}

	shards, err := os.ReadDir(shardDir)
	if err != nil || len(shards) == 0 {
		t.Fatalf("read shard dir: %v", err)
	}
	if err := os.Remove(filepath.Join(shardDir, shards[0].Name())); err != nil {
		t.Fatal(err)
	}
	report, err = fsck.CheckDataset(context.Background(), result.SQLitePath, fsck.Options{})
	if err != nil {
		t.Fatalf("fsck missing: %v", err)
	}
	if report.OK {
		t.Fatal("missing shard was not reported")
	}
	found := false
	for _, issue := range report.Issues {
		if issue.Kind == "missing_shard" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing_shard issue not found: %+v", report.Issues)
	}
}
