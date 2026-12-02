package location_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/location"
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
