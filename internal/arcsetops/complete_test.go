package arcsetops_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func newDataset(t *testing.T, tmp, name string) *datasetops.CreateResult {
	t.Helper()
	ctx := context.Background()
	src := filepath.Join(tmp, "src-"+name)
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		data := make([]byte, 100)
		for j := range data {
			data[j] = byte(i + 1)
		}
		if err := os.WriteFile(filepath.Join(src, "f"+string(rune('0'+i))), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	res, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: name, DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards-"+name), Format: "bin", ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestCompleteM0PreservesHealthAndParity(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newDataset(t, tmp, "complete-m0")
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "complete-m0-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30,
		ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: id}); err != nil {
		t.Fatal(err)
	}
	store := arcset.NewPGStore(pool)
	if err := store.SetHealth(ctx, id, "degraded"); err != nil {
		t.Fatal(err)
	}
	res, err := arcsetops.Complete(ctx, pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "completed" || res.Shards == 0 || res.Stripes == 0 {
		t.Fatalf("unexpected complete result: %+v", res)
	}
	again, err := arcsetops.Complete(ctx, pool, id)
	if err != nil {
		t.Fatalf("idempotent complete: %v", err)
	}
	if again.Status != "completed" {
		t.Fatalf("idempotent status=%s", again.Status)
	}
	a, err := store.FindByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "completed" || a.BuildPhase != "none" {
		t.Fatalf("status=%s phase=%s", a.Status, a.BuildPhase)
	}
	if a.Health != "degraded" || a.ParityDegraded {
		t.Fatalf("complete must not change health/parity: health=%s parity=%t",
			a.Health, a.ParityDegraded)
	}
}

func TestCompleteM0RejectsIncompleteDataCount(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newDataset(t, tmp, "complete-m0-missing")
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "complete-m0-missing-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30,
		ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	// No import-data-shard, so the DATA count does not match shard_count.
	if _, err := arcsetops.Complete(ctx, pool, id); err == nil {
		t.Fatal("complete must reject missing DATA rows")
	}
}

func TestCompleteM2RequiresPADAndEC(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newDataset(t, tmp, "complete-m2")
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "complete-m2-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4+2", Groups: 1, PartitionCapacity: 1 << 30,
		ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.Complete(ctx, pool, id); err == nil {
		t.Fatal("complete must reject an un-padded, un-encoded stripe")
	}

	padRes, err := ecbuild.Pad(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	padDir := filepath.Join(tmp, "pad")
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, padDir); err != nil {
		t.Fatal(err)
	}
	ecRes, err := ecbuild.EC(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	ecDir := filepath.Join(tmp, "ec")
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, ecDir); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.Complete(ctx, pool, id); err != nil {
		t.Fatalf("complete after PAD/EC: %v", err)
	}
}

func TestCompleteM0RejectsECRows(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newDataset(t, tmp, "complete-m0-ec")
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "complete-m0-ec-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30,
		ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := int64(arc.Arcset.ID)
	if _, err := arcsetops.Append(ctx, pool, arcsetops.AppendOptions{
		ArcsetID: id, DatasetDB: ds.SQLitePath,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := builddata.BuildData(ctx, pool, builddata.Options{ArcsetID: id}); err != nil {
		t.Fatal(err)
	}
	sum := "ec-checksum"
	if err := arcset.NewPGStore(pool).InsertShard(ctx, &arcset.ShardRow{
		ArcsetID: id, GroupNo: testIntPtr(0), StripeSeq: testIntPtr(0),
		Pos: testIntPtr(4), Partition: testIntPtr(4),
		FilePath: "04/000E.bin", FileSize: 100, Type: "EC", Checksum: &sum,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.Complete(ctx, pool, id); err == nil {
		t.Fatal("complete must reject EC rows when m=0")
	}
}

func testIntPtr(v int) *int { return &v }
