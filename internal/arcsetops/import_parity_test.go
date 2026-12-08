package arcsetops_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestImportParityPADOnlyDropsOldEC(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	ds := newDataset(t, tmp, "parity-pad-only")
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "parity-pad-only-arc", TargetRoot: filepath.Join(tmp, "arc"),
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

	padDir := filepath.Join(tmp, "pad")
	padRes, err := ecbuild.Pad(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, padDir); err != nil {
		t.Fatal(err)
	}

	ecDir := filepath.Join(tmp, "ec")
	ecRes, err := ecbuild.EC(ctx, pool, ecbuild.Options{ArcsetID: id, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatal(err)
	}
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	if _, err := arcsetops.ImportParity(ctx, pool, id, ecDir); err != nil {
		t.Fatal(err)
	}
	store := arcset.NewPGStore(pool)
	st, err := store.FindStripe(ctx, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.ECCount != 2 || st.ECState != "ready" {
		t.Fatalf("after EC import: ec_count=%d state=%s", st.ECCount, st.ECState)
	}

	if _, err := arcsetops.ImportParity(ctx, pool, id, padDir); err != nil {
		t.Fatal(err)
	}
	st, err = store.FindStripe(ctx, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st.ECCount != 0 || st.ECState != "pending" {
		t.Fatalf("after PAD-only import: ec_count=%d state=%s, want 0/pending",
			st.ECCount, st.ECState)
	}
}
