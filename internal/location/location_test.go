package location_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shard"
)

func TestResolveDatasetFindsPackedShard(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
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

func TestResolveDatasetMarksNonLocalReplicasUnavailable(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "loc-replica-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	// CreateBuilt freezes the SQLite; reopen it writable to add test replicas.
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
	shardStore := shard.NewDatasetStore(dsDB)
	sh, err := shardStore.FindBySeq(ctx, ds.ID, 0)
	if err != nil {
		dsDB.Close()
		t.Fatal(err)
	}
	for _, rep := range []*shard.Replica{
		{ShardID: sh.ID, Kind: "object", Root: "pool-a", RelPath: "key/0000.bin"},
		{ShardID: sh.ID, Kind: "offline", Root: "media-01", RelPath: "0000.bin"},
		{ShardID: sh.ID, Kind: "node", NodeIP: "203.0.113.1", Root: "/remote", RelPath: "0000.bin"},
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
	if len(shards) != 1 {
		t.Fatalf("shards=%d, want 1", len(shards))
	}
	for _, r := range shards[0].Replicas {
		switch r.Kind {
		case "object", "offline", "node":
			if r.Available {
				t.Errorf("%s replica marked available: %+v", r.Kind, r)
			}
			if !strings.HasPrefix(r.Reason, "NEED_STAGE") {
				t.Errorf("%s replica reason=%q, want NEED_STAGE", r.Kind, r.Reason)
			}
		}
	}
}
