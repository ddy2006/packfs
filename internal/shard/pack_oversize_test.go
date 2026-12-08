package shard_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
)

func TestPackOneRejectsOversize(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), make([]byte, 20), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: "oversize-pack", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "tar", ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	dsDB, err := db.OpenDatasetSQLite(res.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer dsDB.Close()
	_, err = shard.PackOne(context.Background(), shard.PackOneOptions{
		DB: dsDB, DatasetDBPath: res.SQLitePath, Seq: 0,
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds shard_max_bytes") {
		t.Fatalf("pack oversize err=%v", err)
	}
}
