package shard_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/shard"
)

func TestMakeShardRejectsTarSplitSegment(t *testing.T) {
	db := setupDB(t)
	cfg := shard.MakeConfig{Format: "tar", DatasetID: 1, SourceRoot: t.TempDir()}
	segs := []shard.SegmentDef{{Path: "a.txt", Offset: 1024, Size: 16}}
	_, err := shard.MakeShardWithWriter(context.Background(), db, shard.NewSQLiteStore(db),
		cfg, segs, filepath.Join(t.TempDir(), "0000.tar"))
	if err == nil {
		t.Fatal("expected tar split segment rejection")
	}
}

func TestMakeShardRejectsUnknownCompress(t *testing.T) {
	db := setupDB(t)
	cfg := shard.MakeConfig{Format: "bin", Compress: "zstd_seekable", DatasetID: 1, SourceRoot: t.TempDir()}
	_, err := shard.MakeShardWithWriter(context.Background(), db, shard.NewSQLiteStore(db),
		cfg, nil, filepath.Join(t.TempDir(), "0000.bin"))
	if err == nil {
		t.Fatal("expected unknown compress rejection")
	}
}
