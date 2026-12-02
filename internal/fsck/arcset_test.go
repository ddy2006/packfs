package fsck_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/fsck"
	"github.com/ddy2006/packfs/internal/pgtest"
)

func TestCheckArcsetHealthy(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("arcset fsck"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "b.txt"), []byte("second file"), 0644); err != nil {
		t.Fatal(err)
	}
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir:       src,
		Name:          "fsck-arcset-ds",
		DBDir:         filepath.Join(tmp, "db"),
		TargetRoot:    filepath.Join(tmp, "shards"),
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	as, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name:              "fsck-arcset",
		TargetRoot:        filepath.Join(tmp, "arc"),
		EC:                "4",
		Groups:            1,
		PartitionCapacity: 1 << 30,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID:  int64(as.Arcset.ID),
		DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: int64(as.Arcset.ID)}); err != nil {
		t.Fatal(err)
	}

	report, err := fsck.CheckArcset(ctx, pool, int64(as.Arcset.ID), fsck.Options{Checksum: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("arcset fsck issues: %+v", report.Issues)
	}
	if report.Shards == 0 {
		t.Fatal("expected at least one shard")
	}
	if report.Files != 2 {
		t.Fatalf("expected 2 files, got %d", report.Files)
	}
}
