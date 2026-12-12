package export_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/export"
	"github.com/ddy2006/packfs/internal/pgtest"
)

func TestExportIncludesDatasetSeqAndLogicalOrder(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		name := filepath.Join(src, "f"+string(rune('0'+i)))
		if err := os.WriteFile(name, make([]byte, 100), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := datasetops.CreateBuilt(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "export-ds", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ds.ShardCount != 4 {
		t.Fatalf("shards=%d, want 4", ds.ShardCount)
	}
	arc, err := arcsetops.Create(ctx, pool, arcsetops.CreateOptions{
		Name: "export-arc", TargetRoot: filepath.Join(tmp, "arc"),
		EC: "4", Groups: 1, PartitionCapacity: 1 << 30, ShardMaxBytes: 100,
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
	for _, seq := range []int{3, 1, 0, 2} {
		if _, err := builddata.ImportShard(ctx, pool, id, ds.Dataset.UID, seq); err != nil {
			t.Fatalf("import seq %d: %v", seq, err)
		}
	}
	if _, err := arcsetops.Complete(ctx, pool, id); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmp, "out")
	if _, err := export.Run(ctx, pool, export.Options{ArcsetID: id, TargetRoot: outDir}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "arcset.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		ManifestVersion int    `json:"manifest_version"`
		ChecksumAlgo    string `json:"checksum_algo"`
		Arcset          struct {
			StripesPerGroup int   `json:"stripes_per_group"`
			ShardMaxBytes   int64 `json:"shard_max_bytes"`
			DataCapacity    int64 `json:"data_capacity"`
		} `json:"arcset"`
		Datasets []struct {
			ShardCount int `json:"shard_count"`
		} `json:"datasets"`
		Shards []struct {
			Type       string `json:"type"`
			DatasetSeq *int   `json:"dataset_seq"`
			Checksum   string `json:"checksum"`
		} `json:"shards"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ManifestVersion != 3 {
		t.Fatalf("manifest_version=%d, want 3", manifest.ManifestVersion)
	}
	if manifest.ChecksumAlgo != "blake3" {
		t.Fatalf("checksum_algo=%q, want blake3", manifest.ChecksumAlgo)
	}
	if manifest.Arcset.StripesPerGroup <= 0 || manifest.Arcset.ShardMaxBytes != 100 {
		t.Fatalf("arcset manifest: %+v", manifest.Arcset)
	}
	wantDataCapacity := 4 * int64(manifest.Arcset.StripesPerGroup) * manifest.Arcset.ShardMaxBytes
	if manifest.Arcset.DataCapacity != wantDataCapacity {
		t.Fatalf("data_capacity=%d, want %d", manifest.Arcset.DataCapacity, wantDataCapacity)
	}
	if len(manifest.Datasets) != 1 || manifest.Datasets[0].ShardCount != 4 {
		t.Fatalf("datasets: %+v", manifest.Datasets)
	}
	var seqs []int
	for _, sh := range manifest.Shards {
		if sh.Type != "DATA" {
			continue
		}
		if sh.DatasetSeq == nil {
			t.Fatalf("DATA shard has no dataset_seq: %+v", sh)
		}
		if sh.Checksum == "" {
			t.Fatalf("DATA shard has no checksum: %+v", sh)
		}
		seqs = append(seqs, *sh.DatasetSeq)
	}
	want := []int{0, 1, 2, 3}
	if len(seqs) != len(want) {
		t.Fatalf("DATA seqs=%v, want %v", seqs, want)
	}
	for i := range want {
		if seqs[i] != want[i] {
			t.Fatalf("DATA seqs=%v, want %v", seqs, want)
		}
	}
}
