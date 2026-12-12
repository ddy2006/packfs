package shardmeta

import (
	"path/filepath"
	"testing"
)

func TestDatasetRoundTrip(t *testing.T) {
	dir := t.TempDir()
	shard := ShardRecord{
		DatasetUID: "uid-1", DatasetKey: "ds1", DatasetSeq: 2, Type: "DATA",
		LogicalPath: "0002.bin", FileSize: 10, Checksum: "abc",
		Segments: []SegmentRecord{{FileID: 1, Offset: 0, Size: 10, FileOffset: 0, FileSize: 10}},
	}
	replicas := []ReplicaRecord{{
		DatasetUID: "uid-1", DatasetSeq: 2, Kind: "global",
		Root: "/data/shard", RelPath: "0002.bin", State: "online",
	}}
	if err := WriteDataset(dir, shard, replicas); err != nil {
		t.Fatal(err)
	}
	shards, reps, err := ReadDataset(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(shards) != 1 || shards[0].LogicalPath != "0002.bin" || shards[0].FileSize != 10 {
		t.Fatalf("unexpected shards: %+v", shards)
	}
	if len(shards[0].Segments) != 1 || shards[0].Segments[0].FileID != 1 {
		t.Fatalf("unexpected segments: %+v", shards[0].Segments)
	}
	if len(reps) != 1 || reps[0].Root != "/data/shard" {
		t.Fatalf("unexpected replicas: %+v", reps)
	}
	if _, err := ReadDatasetReplicas(filepath.Join(dir)); err != nil {
		t.Fatal(err)
	}
}

func TestArcsetRoundTrip(t *testing.T) {
	dir := t.TempDir()
	shards := []ShardRecord{{
		ArcsetID: 1, GroupNo: 0, StripeSeq: 3, Partition: 4, Pos: 5,
		Type: "EC", LogicalPath: "04/003E.bin", FileSize: 100, Checksum: "def",
		PaddedSize: 100,
	}}
	replicas := []ReplicaRecord{{
		ArcsetID: 1, Partition: 4, StripeSeq: 3, Pos: 5, Kind: "global",
		Root: "/data/arc", RelPath: "04/003E.bin", State: "online",
	}}
	if err := WriteArcset(dir, shards, replicas); err != nil {
		t.Fatal(err)
	}
	got, reps, err := ReadArcset(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Type != "EC" || got[0].Pos != 5 {
		t.Fatalf("unexpected shards: %+v", got)
	}
	if len(reps) != 1 || reps[0].Partition != 4 {
		t.Fatalf("unexpected replicas: %+v", reps)
	}
}

func TestRecoveredDataShardsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	shards := []ShardRecord{
		{DatasetUID: "uid-1", DatasetKey: "ds1", DatasetSeq: 0, Type: "DATA",
			GroupNo: 0, StripeSeq: 0, Partition: 0, Pos: 0, LogicalPath: "p0",
			FileSize: 10, Checksum: "a", OriginalSize: 10},
		{DatasetUID: "uid-1", DatasetKey: "ds1", DatasetSeq: 1, Type: "DATA",
			GroupNo: 0, StripeSeq: 0, Partition: 1, Pos: 1, LogicalPath: "p1",
			FileSize: 20, Checksum: "b", OriginalSize: 20},
	}
	replicas := []ReplicaRecord{
		{ArcsetID: 1, Partition: 0, StripeSeq: 0, Pos: 0, Kind: "global",
			Root: "/arc", RelPath: "p0", State: "online"},
	}
	if err := WriteArcsetDataShards(dir, shards, replicas); err != nil {
		t.Fatal(err)
	}
	got, reps, err := ReadArcsetData(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[1].DatasetSeq != 1 || got[1].Checksum != "b" {
		t.Fatalf("unexpected recovered data: %+v", got)
	}
	if len(reps) != 1 || reps[0].RelPath != "p0" {
		t.Fatalf("unexpected replicas: %+v", reps)
	}
}

func TestRecoveredDataRoundTrip(t *testing.T) {
	dir := t.TempDir()
	shard := ShardRecord{
		DatasetUID: "uid-1", DatasetKey: "ds1", DatasetSeq: 0,
		GroupNo: 0, StripeSeq: 0, Partition: 0, Pos: 0, Type: "DATA",
		LogicalPath: "00/000D-ds1-0000.bin", FileSize: 10, Checksum: "abc",
		PaddedSize: 10, OriginalSize: 10,
	}
	if err := WriteArcsetData(dir, shard, nil); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadArcsetData(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].DatasetUID != "uid-1" || got[0].DatasetSeq != 0 {
		t.Fatalf("unexpected recovered data: %+v", got)
	}
}
