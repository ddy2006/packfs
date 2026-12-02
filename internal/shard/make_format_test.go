package shard_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/shard"
)

func TestPackShardRejectsTarSplitSegment(t *testing.T) {
	cfg := shard.MakeConfig{Format: "tar", SourceRoot: t.TempDir()}
	segs := []shard.SegmentDef{{Path: "a.txt", Offset: 1024, Size: 16}}
	_, err := shard.PackShardFile(cfg, segs, filepath.Join(t.TempDir(), "0000.tar"))
	if err == nil {
		t.Fatal("expected tar split segment rejection")
	}
}

func TestPackShardRejectsUnknownCompress(t *testing.T) {
	cfg := shard.MakeConfig{Format: "bin", Compress: "zstd_seekable", SourceRoot: t.TempDir()}
	_, err := shard.PackShardFile(cfg, nil, filepath.Join(t.TempDir(), "0000.bin"))
	if err == nil {
		t.Fatal("expected unknown compress rejection")
	}
}

func TestPackShardWritesBinAndSegments(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.txt"), []byte("world!"), 0644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "0000.bin")
	res, err := shard.PackShardFile(shard.MakeConfig{
		Format: "bin", SourceRoot: root,
	}, []shard.SegmentDef{
		{Path: "a.txt", Size: 5, FileID: 1, FileSize: 5},
		{Path: "b.txt", Size: 6, FileID: 2, FileSize: 6},
	}, out)
	if err != nil {
		t.Fatalf("PackShardFile: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "helloworld!" {
		t.Fatalf("content=%q", got)
	}
	if res.Size != 11 || len(res.SegmentInfos) != 2 {
		t.Fatalf("result=%+v", res)
	}
	if res.SegmentInfos[1].FileID != 2 || res.SegmentInfos[1].FileSize != 6 {
		t.Fatalf("segment metadata=%+v", res.SegmentInfos[1])
	}
}
