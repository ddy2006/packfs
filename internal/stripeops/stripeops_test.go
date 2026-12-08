package stripeops_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/stripeops"
)

func TestListAndShowStripe(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f"), make([]byte, 100), 0644); err != nil {
		t.Fatal(err)
	}
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "stripe-list-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "stripe-list-arc", TargetRoot: filepath.Join(tmp, "arc"),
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

	list, err := stripeops.List(ctx, pool, stripeops.ListOptions{ArcsetID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Stripes) != 1 || list.Stripes[0].State != "open" {
		t.Fatalf("unexpected list: %+v", list)
	}
	show, err := stripeops.Show(ctx, pool, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if show.State != "open" || len(show.Positions) != 6 || len(show.Missing) != 5 {
		t.Fatalf("unexpected show: %+v", show)
	}
}
