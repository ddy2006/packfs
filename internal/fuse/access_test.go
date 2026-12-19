package fuse

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
)

func TestIndexOnAccessReportsDataset(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("access hook payload"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "access-ds",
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
		DatasetUID:  result.Dataset.UID,
		DatasetRoot: shardDir,
		Format:      "bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 2)
	idx.OnAccess = func(uid string) { events <- uid }
	fh := &fileHandle{idx: idx, segments: idx.Files["a.txt"]}
	if _, errno := fh.Read(ctx, make([]byte, 5), 0); errno != 0 {
		t.Fatalf("read errno=%v", errno)
	}
	select {
	case uid := <-events:
		if uid != result.Dataset.UID {
			t.Fatalf("onAccess uid=%q, want %q", uid, result.Dataset.UID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnAccess callback was not invoked")
	}
}
