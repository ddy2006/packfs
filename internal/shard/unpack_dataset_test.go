package shard_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
)

func TestUnpackDatasetCrossShardBin(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	target := filepath.Join(tmp, "unpack")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 300*1024)
	for i := range data {
		data[i] = byte(i % 251)
	}
	if err := os.WriteFile(filepath.Join(src, "large.bin"), data, 0644); err != nil {
		t.Fatal(err)
	}

	result, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "split-bin",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 64 * 1024,
	})
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	if result.ShardCount < 2 {
		t.Fatalf("expected split shards, got %d", result.ShardCount)
	}

	dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dsDB.Close()
	if _, err := shard.UnpackDataset(context.Background(), shard.NewDatasetStore(dsDB),
		result.Dataset.ID, shardDir, target, "", "bin"); err != nil {
		t.Fatalf("unpack dataset: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(target, "large.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("unpacked data mismatch: got %d bytes, want %d", len(got), len(data))
	}
}

func TestUnpackDatasetCompressedBin(t *testing.T) {
	for _, compress := range []string{"segment:zstd", "zstd"} {
		t.Run(compress, func(t *testing.T) {
			tmp := t.TempDir()
			src := filepath.Join(tmp, "src")
			shardDir := filepath.Join(tmp, "shards")
			target := filepath.Join(tmp, "unpack")
			if err := os.MkdirAll(src, 0755); err != nil {
				t.Fatal(err)
			}
			data := make([]byte, 300*1024)
			for i := range data {
				data[i] = byte(i % 251)
			}
			if err := os.WriteFile(filepath.Join(src, "large.bin"), data, 0644); err != nil {
				t.Fatal(err)
			}
			result, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
				RootDir: src, Name: "compressed-" + compress,
				DBDir: filepath.Join(tmp, "db"), TargetRoot: shardDir,
				Format: "bin", Compress: compress, ShardMaxBytes: 64 * 1024,
			})
			if err != nil {
				t.Fatalf("create dataset: %v", err)
			}
			dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
			if err != nil {
				t.Fatal(err)
			}
			defer dsDB.Close()
			if _, err := shard.UnpackDataset(context.Background(), shard.NewDatasetStore(dsDB),
				result.Dataset.ID, shardDir, target, compress, "bin"); err != nil {
				t.Fatalf("unpack dataset: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(target, "large.bin"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("unpacked data mismatch")
			}
		})
	}
}

func TestTarShardSegmentPointsAtPayload(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	data := []byte("tar payload must be readable through segment offsets")
	if err := os.WriteFile(filepath.Join(src, "a.txt"), data, 0644); err != nil {
		t.Fatal(err)
	}

	result, err := datasetops.CreateBuilt(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "tar-offset",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "tar",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("create dataset: %v", err)
	}
	dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dsDB.Close()

	store := shard.NewDatasetStore(dsDB)
	shards, err := store.FindByDataset(context.Background(), result.Dataset.ID)
	if err != nil || len(shards) != 1 {
		t.Fatalf("shards=%d err=%v", len(shards), err)
	}
	infos, err := store.ListUnpackInfo(context.Background(), shards[0].ID)
	if err != nil || len(infos) != 1 {
		t.Fatalf("infos=%d err=%v", len(infos), err)
	}
	raw, err := os.ReadFile(filepath.Join(shardDir, shards[0].FilePath))
	if err != nil {
		t.Fatal(err)
	}
	start := infos[0].Offset
	end := start + infos[0].Size
	if start < 0 || end > int64(len(raw)) {
		t.Fatalf("segment range %d:%d outside shard size %d", start, end, len(raw))
	}
	if !bytes.Equal(raw[start:end], data) {
		t.Fatalf("segment bytes do not match payload: got %q", raw[start:end])
	}
}
