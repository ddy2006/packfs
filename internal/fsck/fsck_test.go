package fsck_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/fsck"
)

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
