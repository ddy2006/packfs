package fsops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
)

func TestOpenDatasetStoreRootLayout(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	storeRoot := filepath.Join(tmp, "store")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("fsops"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsops-store-ds",
		StoreRoot:     storeRoot,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	datasetsDir := filepath.Join(storeRoot, "datasets")
	key, _ := result.Dataset.Metadata["dataset_key"].(string)
	for _, sourceRoot := range []string{datasetsDir, filepath.Join(datasetsDir, key)} {
		mount, err := OpenDataset(ctx, sourceRoot, "", "")
		if err != nil {
			t.Fatalf("open dataset from %s: %v", sourceRoot, err)
		}
		if mount.FsName != "packfs:dataset:"+result.Dataset.UID {
			t.Fatalf("fs name=%q", mount.FsName)
		}
		mount.Close()
	}
	mount, err := OpenDataset(ctx, datasetsDir, "", result.Dataset.UID)
	if err != nil {
		t.Fatalf("open dataset by uid: %v", err)
	}
	mount.Close()
}

func TestOpenDatasetUsesReplicaPath(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	altDir := filepath.Join(tmp, "alt")
	dbDir := filepath.Join(tmp, "db")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("replica"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsops-replica-ds",
		DBDir:         dbDir,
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

	mount, err := OpenDataset(ctx, dbDir, "", "")
	if err != nil {
		t.Fatalf("open dataset: %v", err)
	}
	defer mount.Close()
	segs := mount.Index.Files["a.txt"]
	if len(segs) != 1 {
		t.Fatalf("segments for a.txt = %d", len(segs))
	}
	want := filepath.Join(altDir, shardName)
	if segs[0].ShardPath != want {
		t.Fatalf("shard path = %q, want %q", segs[0].ShardPath, want)
	}
}

func TestOpenDatasetAndAbsorbedDetection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	dbDir := filepath.Join(tmp, "db")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("fsops"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsops-ds",
		DBDir:         dbDir,
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}

	mount, err := OpenDataset(ctx, dbDir, "", "")
	if err != nil {
		t.Fatalf("open dataset: %v", err)
	}
	if mount.FsName != "packfs:dataset:"+result.Dataset.UID {
		t.Fatalf("fs name=%q", mount.FsName)
	}
	if len(mount.Index.Files) != 1 {
		t.Fatalf("index files=%d", len(mount.Index.Files))
	}
	mount.Close()

	shards, err := os.ReadDir(shardDir)
	if err != nil || len(shards) == 0 {
		t.Fatalf("read shards: %v", err)
	}
	if err := os.Remove(filepath.Join(shardDir, shards[0].Name())); err != nil {
		t.Fatal(err)
	}
	mount, err = OpenDataset(ctx, dbDir, "", "")
	if err != nil {
		t.Fatalf("lazy mount should succeed without shard files: %v", err)
	}
	mount.Close()
}
