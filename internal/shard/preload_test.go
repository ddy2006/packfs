package shard_test

import (
	"context"
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestPreloadOneExistingShard(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardRoot := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	data := []byte("preloaded shard data")
	if err := os.WriteFile(filepath.Join(src, "a.bin"), data, 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: "preload", DatasetDB: filepath.Join(tmp, "dataset.db"),
		TargetRoot: shardRoot, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.ShardCount != 1 {
		t.Fatalf("shards=%d", res.ShardCount)
	}
	if err := os.MkdirAll(shardRoot, 0755); err != nil {
		t.Fatal(err)
	}
	expected := filepath.Join(shardRoot, "0000.bin")
	if err := os.WriteFile(expected, data, 0644); err != nil {
		t.Fatal(err)
	}

	sqlDB, err := db.OpenDatasetSQLite(res.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	pre, err := shard.PreloadOne(context.Background(), shard.PreloadOneOptions{
		DB: sqlDB, DatasetDBPath: res.SQLitePath, Seq: 0, ChunkSize: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%x", checksum.Sum256(data))
	if pre.Checksum != want {
		t.Fatalf("checksum=%s want=%s", pre.Checksum, want)
	}
	if pre.FileSize != int64(len(data)) {
		t.Fatalf("size=%d", pre.FileSize)
	}
	if len(pre.Segments) != 1 || pre.Segments[0].Offset != 0 || pre.Segments[0].Size != int64(len(data)) {
		t.Fatalf("segments=%+v", pre.Segments)
	}

	metaDir := filepath.Join(tmp, "meta")
	if err := shardmeta.WriteDataset(metaDir, shardmeta.ShardRecord{
		DatasetUID: pre.DatasetUID, DatasetKey: pre.DatasetKey, DatasetSeq: pre.Seq,
		Type: "DATA", LogicalPath: pre.LogicalPath, FileSize: pre.FileSize,
		Checksum: pre.Checksum, Segments: pre.Segments,
	}, pre.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := datasetops.ImportShard(context.Background(), res.SQLitePath, metaDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := datasetops.MarkBuilt(context.Background(), res.SQLitePath); err != nil {
		t.Fatal(err)
	}
}

func TestPreloadRejectsExternalSourcePath(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardRoot := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.bin"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: "preload-external", DatasetDB: filepath.Join(tmp, "dataset.db"),
		TargetRoot: shardRoot, Format: "bin", ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(tmp, "external.bin")
	if err := os.WriteFile(external, []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.OpenDatasetSQLite(res.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	if _, err := shard.PreloadOne(context.Background(), shard.PreloadOneOptions{
		DB: sqlDB, DatasetDBPath: res.SQLitePath, Seq: 0, SourcePath: external,
	}); err == nil {
		t.Fatal("expected external source path to be rejected")
	}
}
