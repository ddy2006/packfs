package recoverec

import (
	"context"
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestRunStripeRecoversCorruptDATA(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		data := make([]byte, 100)
		for j := range data {
			data[j] = byte(i + 1)
		}
		name := filepath.Join(src, fmt.Sprintf("f%d.txt", i))
		if err := os.WriteFile(name, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "recover-stripe-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 200,
	})
	if err != nil {
		t.Fatal(err)
	}
	arcRoot := filepath.Join(tmp, "arc")
	as, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "recover-stripe", TargetRoot: arcRoot, EC: "4+2",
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

	resolved, err := location.ResolveArcset(ctx, pool, arcID, location.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var data *location.ShardPath
	for i := range resolved {
		if resolved[i].Type == "DATA" && resolved[i].GroupNo == 0 && resolved[i].StripeSeq == 0 && resolved[i].Pos == 0 {
			data = &resolved[i]
			break
		}
	}
	if data == nil {
		t.Fatal("DATA pos 0 not found")
	}
	var path string
	for _, r := range data.Replicas {
		if r.Available {
			path = r.Path
			break
		}
	}
	if path == "" {
		t.Fatalf("DATA pos 0 has no available replica: %+v", data.Replicas)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, info.Size()), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := RunStripe(ctx, pool, StripeOptions{
		ArcsetID: arcID, Group: 0, StripeSeq: 0, OutputDir: arcRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Recovered) != 1 || result.Recovered[0].Pos != 0 {
		t.Fatalf("unexpected recovered shards: %+v", result.Recovered)
	}
	if result.Recovered[0].Checksum != data.Checksum {
		t.Fatalf("recovered checksum=%s want %s", result.Recovered[0].Checksum, data.Checksum)
	}
	recoveredPath := filepath.Join(arcRoot, result.Recovered[0].LogicalPath)
	got, err := os.ReadFile(recoveredPath)
	if err != nil {
		t.Fatal(err)
	}
	if sum := fmt.Sprintf("%x", checksum.Sum256(got)); sum != data.Checksum {
		t.Fatalf("recovered file checksum=%s want %s", sum, data.Checksum)
	}
}
