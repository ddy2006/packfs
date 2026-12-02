package fuse

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
)

func TestReadTarAndSplitBin(t *testing.T) {
	ctx := context.Background()

	t.Run("tar", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "src")
		shardDir := filepath.Join(tmp, "shards")
		if err := os.MkdirAll(src, 0755); err != nil {
			t.Fatal(err)
		}
		data := []byte("packfs tar payload")
		if err := os.WriteFile(filepath.Join(src, "a.txt"), data, 0644); err != nil {
			t.Fatal(err)
		}
		result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
			RootDir:       src,
			Name:          "tar-read",
			DBDir:         filepath.Join(tmp, "db"),
			TargetRoot:    shardDir,
			Format:        "tar",
			ShardMaxBytes: 1 << 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer dsDB.Close()
		idx, err := BuildIndex(ctx, dsDB, MountOptions{
			DatasetID:   result.Dataset.ID,
			DatasetRoot: shardDir,
			Format:      "tar",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, idx, "a.txt"); !bytes.Equal(got, data) {
			t.Fatalf("tar read: got %q want %q", got, data)
		}
	})

	t.Run("split bin", func(t *testing.T) {
		tmp := t.TempDir()
		src := filepath.Join(tmp, "src")
		shardDir := filepath.Join(tmp, "shards")
		if err := os.MkdirAll(src, 0755); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 300*1024)
		for i := range data {
			data[i] = byte(i % 253)
		}
		if err := os.WriteFile(filepath.Join(src, "large.bin"), data, 0644); err != nil {
			t.Fatal(err)
		}
		result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
			RootDir:       src,
			Name:          "split-read",
			DBDir:         filepath.Join(tmp, "db"),
			TargetRoot:    shardDir,
			Format:        "bin",
			ShardMaxBytes: 64 * 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
		if err != nil {
			t.Fatal(err)
		}
		defer dsDB.Close()
		idx, err := BuildIndex(ctx, dsDB, MountOptions{
			DatasetID:   result.Dataset.ID,
			DatasetRoot: shardDir,
			Format:      "bin",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, idx, "large.bin"); !bytes.Equal(got, data) {
			t.Fatalf("split bin read mismatch: got %d bytes want %d", len(got), len(data))
		}
	})
}

func TestOpenChecksWriteAndMissingShard(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("fuse open"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "open-check",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	dsDB, err := db.OpenDatasetSQLite(result.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dsDB.Close()
	idx, err := BuildIndex(ctx, dsDB, MountOptions{
		DatasetID:   result.Dataset.ID,
		DatasetRoot: shardDir,
		Format:      "bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	node := &fileNode{idx: idx, segments: idx.Files["a.txt"]}
	if _, _, errno := node.Open(ctx, uint32(syscall.O_WRONLY)); errno != syscall.EROFS {
		t.Fatalf("write open errno=%v, want EROFS", errno)
	}

	shards, err := os.ReadDir(shardDir)
	if err != nil || len(shards) == 0 {
		t.Fatalf("read shard dir: %v", err)
	}
	if err := os.Remove(filepath.Join(shardDir, shards[0].Name())); err != nil {
		t.Fatal(err)
	}
	if _, _, errno := node.Open(ctx, 0); errno != syscall.ENOENT {
		t.Fatalf("missing shard errno=%v, want ENOENT", errno)
	}
}

func TestISOFormatRejectedForMount(t *testing.T) {
	if err := ValidateFormatForMount("iso"); err == nil {
		t.Fatal("expected ISO mount rejection")
	}
}

func readAll(t *testing.T, idx *Index, path string) []byte {
	t.Helper()
	segs := idx.Files[path]
	if len(segs) == 0 {
		t.Fatalf("no segments for %s", path)
	}
	var total int64
	for _, seg := range segs {
		total += seg.Size
	}
	fh := &fileHandle{idx: idx, segments: segs}
	var out []byte
	for int64(len(out)) < total {
		buf := make([]byte, 7)
		res, errno := fh.Read(context.Background(), buf, int64(len(out)))
		if errno != 0 {
			t.Fatalf("read %s at %d: errno=%v", path, len(out), errno)
		}
		if res == nil {
			break
		}
		chunk, _ := res.Bytes(nil)
		res.Done()
		if len(chunk) == 0 {
			break
		}
		out = append(out, chunk...)
	}
	if int64(len(out)) != total {
		t.Fatalf("read %s: got %d bytes want %d", path, len(out), total)
	}
	return out
}
