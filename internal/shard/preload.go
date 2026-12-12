package shard

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

// PreloadOneOptions selects one planned DATA shard that already exists as a
// file. Preload hashes the file and emits metadata; it does not copy data.
type PreloadOneOptions struct {
	DB            *sql.DB
	DatasetDBPath string
	DatasetID     int
	Seq           int
	SourcePath    string // optional; default <shard_root>/<logical_path>
	ChunkSize     int
}

// PreloadOne computes the BLAKE3-256 checksum of an existing planned shard and returns
// the same metadata shape as PackOne.
func PreloadOne(ctx context.Context, opts PreloadOneOptions) (*PackOneResult, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("dataset sqlite is required")
	}

	ds, err := loadDatasetForPack(ctx, opts.DB, opts.DatasetID)
	if err != nil {
		return nil, err
	}
	format := metaString(ds.metadata, "format")
	if format == "" {
		format = "bin"
	}
	compress := metaString(ds.metadata, "compress")
	if format != "bin" || compress != "" {
		return nil, fmt.Errorf("shard preload supports uncompressed bin shards only (format=%s compress=%s)",
			format, compress)
	}

	shardID, logicalPath, err := findPlannedShard(ctx, opts.DB, ds.id, opts.Seq)
	if err != nil {
		return nil, err
	}
	segs, err := loadPlanSegments(ctx, opts.DB, shardID)
	if err != nil {
		return nil, err
	}
	if len(segs) == 0 {
		return nil, fmt.Errorf("planned shard has no segments: dataset_seq=%d", opts.Seq)
	}

	outputDir := metaString(ds.metadata, "shard_root")
	if outputDir == "" {
		if opts.DatasetDBPath == "" {
			return nil, fmt.Errorf("shard_root is not set and dataset db path is empty")
		}
		outputDir = filepath.Join(filepath.Dir(opts.DatasetDBPath), "shard")
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return nil, fmt.Errorf("resolve output directory: %w", err)
	}
	expectedPath := filepath.Join(outputDir, logicalPath)

	sourcePath := opts.SourcePath
	if sourcePath == "" {
		sourcePath = expectedPath
	}
	sourcePath, err = filepath.Abs(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("resolve source path: %w", err)
	}
	if filepath.Clean(sourcePath) != filepath.Clean(expectedPath) {
		return nil, fmt.Errorf("preloaded shard must be at planned path %s, got %s",
			expectedPath, sourcePath)
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("stat preloaded shard %s: %w", sourcePath, err)
	}

	var expectedSize int64
	for _, seg := range segs {
		expectedSize += seg.size
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return nil, fmt.Errorf("preloaded shard size mismatch: %s want=%d got=%d",
			sourcePath, expectedSize, info.Size())
	}

	sum, size, err := shardio.HashFile(sourcePath, opts.ChunkSize)
	if err != nil {
		return nil, fmt.Errorf("hash preloaded shard: %w", err)
	}
	if size != info.Size() {
		return nil, fmt.Errorf("preloaded shard changed while hashing: %s", sourcePath)
	}

	out := &PackOneResult{
		DatasetUID:  ds.uid,
		DatasetKey:  metaString(ds.metadata, "dataset_key"),
		Seq:         opts.Seq,
		LogicalPath: logicalPath,
		OutputPath:  sourcePath,
		FileSize:    size,
		Checksum:    sum,
	}
	var offset int64
	for _, seg := range segs {
		out.Segments = append(out.Segments, shardmeta.SegmentRecord{
			FileID: seg.fileID, Offset: offset, Size: seg.size, Csize: 0,
			FileOffset: seg.fileOffset, FileSize: seg.fileSize,
		})
		offset += seg.size
	}
	out.Replicas = []shardmeta.ReplicaRecord{{
		DatasetUID: ds.uid,
		DatasetSeq: opts.Seq,
		Kind:       "global",
		Root:       outputDir,
		RelPath:    logicalPath,
		State:      "online",
		Priority:   0,
	}}
	return out, nil
}
