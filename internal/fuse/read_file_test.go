package fuse

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
)

func TestIndexReadFileStreamsContent(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("abcdef"), 1000)
	if err := os.WriteFile(filepath.Join(src, "a.bin"), want, 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "read-ds",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    filepath.Join(tmp, "shards"),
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
		DatasetRoot: filepath.Join(tmp, "shards"),
		Format:      "bin",
	})
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 1)
	idx.OnAccess = func(uid string) { events <- uid }
	var out bytes.Buffer
	n, err := idx.ReadFile(&out, "a.bin")
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if n != int64(len(want)) || !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("ReadFile wrote %d bytes, match=%v", n, bytes.Equal(out.Bytes(), want))
	}
	select {
	case uid := <-events:
		if uid != result.Dataset.UID {
			t.Fatalf("OnAccess uid=%q", uid)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("OnAccess callback was not invoked")
	}
	if _, err := idx.ReadFile(&bytes.Buffer{}, "missing"); !os.IsNotExist(err) {
		t.Fatalf("missing file err = %v", err)
	}
}
