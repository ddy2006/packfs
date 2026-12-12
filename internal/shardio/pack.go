package shardio

import (
	"fmt"
	"os"
	"path/filepath"
)

// PackConfig controls bin shard packing.
type PackConfig struct {
	Compress   string
	SourceRoot string
	Mode       Mode
	ChunkSize  int
}

// Segment describes one source range to pack.
type Segment struct {
	Path     string
	Offset   int64
	Size     int64
	FileID   int
	FileSize int64
}

// SegmentInfo is the physical placement of one segment in the packed shard.
type SegmentInfo struct {
	Offset     int64
	Size       int64
	Csize      int64
	FileID     int
	FileOffset int64
	FileSize   int64
}

// PackResult is the output of one bin pack operation.
type PackResult struct {
	Path         string
	Size         int64
	Checksum     string
	Segments     int
	SegmentInfos []SegmentInfo
}

// PackBin packs segments into a bin shard using the selected mode.
func PackBin(cfg PackConfig, segs []Segment, outputPath string) (*PackResult, error) {
	mode, err := ResolveMode(string(cfg.Mode))
	if err != nil {
		return nil, err
	}
	if err := ValidateCompress(cfg.Compress); err != nil {
		return nil, err
	}
	cfg.Mode = mode
	cfg.ChunkSize = NormalizeChunkSize(cfg.ChunkSize)
	if mode.IsLegacy() {
		return packBinLegacy(cfg, segs, outputPath)
	}
	return packBinStream(cfg, segs, outputPath)
}

func sourcePath(root, path string) string {
	if root == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func printPackResult(outputPath string, size int64, checksum string, segments int) {
	fmt.Fprintf(os.Stderr, "created shard %s (%d bytes, checksum=%s, %d segments)\n",
		outputPath, size, checksum, segments)
}
