package dataset_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
)

func TestCreateFromDir(t *testing.T) {
	ctx := context.Background()
	sqlDB, err := db.OpenDatasetSQLite(filepath.Join(t.TempDir(), "dataset.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	store := dataset.NewDatasetStore(sqlDB)

	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, "subdir"), 0755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "b.txt"), []byte("world"), 0644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "subdir", "c.txt"), []byte("nested"), 0644); err != nil {
		t.Fatalf("write c.txt: %v", err)
	}

	if _, err := dataset.CreateFromDirWithOptions(ctx, store, tmpDir, "from-dir-ds", dataset.CreateOptions{}); err != nil {
		t.Fatalf("CreateFromDirWithOptions: %v", err)
	}

	ds, err := store.FindByName(ctx, "from-dir-ds")
	if err != nil {
		t.Fatalf("FindByName after CreateFromDirWithOptions: %v", err)
	}
	if ds.CurrentPath != tmpDir {
		t.Errorf("CurrentPath: got %q, want %q", ds.CurrentPath, tmpDir)
	}

	gotFiles, err := store.ListFiles(ctx, ds.ID)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(gotFiles) != 3 {
		t.Errorf("expected 3 files, got %d", len(gotFiles))
	}
}
