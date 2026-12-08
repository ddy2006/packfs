package fsck_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/fsck"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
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
		ShardMaxBytes:     1 << 20,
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

func TestCheckArcsetECChecksumAndPADSize(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("f%d.txt", i)),
			bytes.Repeat([]byte{byte(i + 1)}, 100), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "fsck-ec-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	as, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "fsck-ec", TargetRoot: filepath.Join(tmp, "arc"), EC: "4+2",
		Groups: 1, PartitionCapacity: 1 << 30,
		ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	arcID := int64(as.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: arcID, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: arcID}); err != nil {
		t.Fatal(err)
	}
	padRes, err := ecbuild.Pad(ctx, pool, ecbuild.Options{ArcsetID: arcID, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	padDir := filepath.Join(tmp, "pad")
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, arcID, padDir); err != nil {
		t.Fatal(err)
	}
	ecRes, err := ecbuild.EC(ctx, pool, ecbuild.Options{ArcsetID: arcID, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	ecDir := filepath.Join(tmp, "ec")
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, arcID, ecDir); err != nil {
		t.Fatal(err)
	}

	report, err := fsck.CheckArcset(ctx, pool, arcID, fsck.Options{EC: true})
	if err != nil {
		t.Fatal(err)
	}
	if !report.OK {
		t.Fatalf("healthy EC arcset issues: %+v", report.Issues)
	}

	ecPath := filepath.Join(ecRes.Replicas[0].Root, ecRes.Replicas[0].RelPath)
	ecInfo, err := os.Stat(ecPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ecPath, make([]byte, ecInfo.Size()), 0644); err != nil {
		t.Fatal(err)
	}
	report, err = fsck.CheckArcset(ctx, pool, arcID, fsck.Options{EC: true})
	if err != nil {
		t.Fatal(err)
	}
	if report.OK || !hasIssue(report.Issues, "ec_checksum") {
		t.Fatalf("corrupt EC should report ec_checksum: %+v", report.Issues)
	}

	padPath := filepath.Join(padRes.Replicas[0].Root, padRes.Replicas[0].RelPath)
	if err := os.WriteFile(padPath, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	report, err = fsck.CheckArcset(ctx, pool, arcID, fsck.Options{EC: true})
	if err != nil {
		t.Fatal(err)
	}
	if !hasIssue(report.Issues, "pad_size") {
		t.Fatalf("non-zero PAD should report pad_size: %+v", report.Issues)
	}
}

func hasIssue(issues []fsck.Issue, kind string) bool {
	for _, issue := range issues {
		if issue.Kind == kind {
			return true
		}
	}
	return false
}
