package fsops

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
)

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
