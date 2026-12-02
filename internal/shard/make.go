package shard

import (
	"fmt"
	"io"
	"os"
)

// MakeConfig holds configuration for making a shard file.
type MakeConfig struct {
	Format     string // bin / tar / iso
	Compress   string // empty / zstd / xz / segment:zstd / segment:xz
	SourceRoot string // root directory for source files
}

// SegmentInfo is the physical placement of one segment inside a packed shard.
type SegmentInfo struct {
	Offset     int64
	Size       int64
	Csize      int64
	FileID     int
	FileOffset int64
	FileSize   int64
}

// rawSegmentInfo is the internal per-format accumulator for SegmentInfo.
type rawSegmentInfo struct {
	offset     int64
	size       int64
	csize      int64
	fileID     int
	fileOffset int64
	fileSize   int64
}

func makeSegmentInfos(segInfos []rawSegmentInfo) []SegmentInfo {
	out := make([]SegmentInfo, len(segInfos))
	for i, si := range segInfos {
		out[i] = SegmentInfo{
			Offset: si.offset, Size: si.size, Csize: si.csize,
			FileID: si.fileID, FileOffset: si.fileOffset, FileSize: si.fileSize,
		}
	}
	return out
}

// MakeResult holds the result of making a shard.
type MakeResult struct {
	Path         string
	Size         int64
	Checksum     string
	Segments     int
	SegmentInfos []SegmentInfo
}

// PackShardFile writes one shard file without touching any database.
func PackShardFile(cfg MakeConfig, segs []SegmentDef, outputPath string) (*MakeResult, error) {
	if cfg.Format == "" {
		cfg.Format = "bin"
	}
	if err := ValidateFormat(cfg.Format); err != nil {
		return nil, err
	}
	if err := ValidateCompress(cfg.Compress); err != nil {
		return nil, err
	}
	switch cfg.Format {
	case "tar":
		return makeTar(cfg, segs, outputPath)
	case "iso":
		return makeIso(cfg, segs, outputPath)
	case "bin":
		return makeBin(cfg, segs, outputPath)
	default:
		return nil, fmt.Errorf("unknown shard format: %s", cfg.Format)
	}
}

// ValidateFormat checks a dataset shard format.
func ValidateFormat(format string) error {
	switch format {
	case "bin", "tar", "iso":
		return nil
	default:
		return fmt.Errorf("unsupported shard format %q (want bin, tar, or iso)", format)
	}
}

// ValidateCompress checks a supported compression mode. Unsupported modes are
// rejected instead of being silently treated as uncompressed.
func ValidateCompress(compress string) error {
	switch compress {
	case "", "zstd", "xz", "segment:zstd", "segment:xz":
		return nil
	default:
		return fmt.Errorf("unsupported compress mode %q", compress)
	}
}

// readSourceSegment reads size bytes at offset from f. size <= 0 means read
// from offset to EOF.
func readSourceSegment(f *os.File, offset, size int64) ([]byte, error) {
	if offset < 0 || size < 0 {
		return nil, fmt.Errorf("invalid segment range offset=%d size=%d", offset, size)
	}
	if size > 0 {
		buf := make([]byte, size)
		if _, err := f.ReadAt(buf, offset); err != nil {
			return nil, err
		}
		return buf, nil
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(f)
}

// validateSegmentForFormat rejects split segments for archive formats that
// cannot represent a file across multiple shards.
func validateSegmentForFormat(format string, seg SegmentDef, fileSize int64) error {
	if format == "bin" {
		return nil
	}
	if seg.Offset != 0 {
		return fmt.Errorf("%s does not support split segments (offset=%d)", format, seg.Offset)
	}
	if seg.Size > 0 && fileSize > 0 && seg.Size != fileSize {
		return fmt.Errorf("%s does not support partial file segments (size=%d file_size=%d)",
			format, seg.Size, fileSize)
	}
	return nil
}

// parseCompressMode splits compress config into component flags.
func parseCompressMode(compress string) (isSegment, isShard, isXZ bool) {
	switch compress {
	case "segment:zstd", "segment:xz":
		isSegment = true
	case "zstd", "xz":
		isShard = true
	}
	isXZ = compress == "xz" || compress == "segment:xz"
	return
}
