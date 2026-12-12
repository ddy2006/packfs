package shardio

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/checksum"
)

// packBinLegacy is the previous whole-segment bin implementation. It is kept
// for baseline comparison and must remain behaviorally compatible.
func packBinLegacy(cfg PackConfig, segs []Segment, outputPath string) (*PackResult, error) {
	isSegmentCompress, isShardCompress, isXZ := ParseCompressMode(cfg.Compress)

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}

	out, err := os.Create(outputPath)
	if err != nil {
		return nil, fmt.Errorf("create shard file %s: %w", outputPath, err)
	}
	defer out.Close()

	var segInfos []SegmentInfo
	var totalSize int64
	shardHash := checksum.New()

	var shardCompressor io.WriteCloser
	if isShardCompress {
		shardCompressor, err = NewCompressor(out, isXZ)
		if err != nil {
			return nil, err
		}
	}

	for _, seg := range segs {
		srcPath := sourcePath(cfg.SourceRoot, seg.Path)

		f, err := os.Open(srcPath)
		if err != nil {
			return nil, fmt.Errorf("open source file %s: %w", seg.Path, err)
		}
		rawData, err := readSourceSegment(f, seg.Offset, seg.Size)
		_ = f.Close()
		if err != nil {
			return nil, fmt.Errorf("read source file %s: %w", seg.Path, err)
		}

		offset := totalSize
		writeData := rawData
		var csize int64

		if isSegmentCompress {
			writeData, err = CompressBytes(rawData, isXZ)
			if err != nil {
				return nil, fmt.Errorf("compress segment %s: %w", seg.Path, err)
			}
			csize = int64(len(writeData))
		}

		if isShardCompress {
			if _, err := shardCompressor.Write(rawData); err != nil {
				return nil, fmt.Errorf("write compressed shard: %w", err)
			}
			totalSize += int64(len(rawData))
		} else {
			if _, err := out.Write(writeData); err != nil {
				return nil, fmt.Errorf("write shard: %w", err)
			}
			_, _ = shardHash.Write(writeData)
			totalSize += int64(len(writeData))
		}

		segInfos = append(segInfos, SegmentInfo{
			Offset:     offset,
			Size:       int64(len(rawData)),
			Csize:      csize,
			FileID:     seg.FileID,
			FileOffset: seg.Offset,
			FileSize:   seg.FileSize,
		})
	}

	shardFileSize := totalSize
	if isShardCompress {
		if err := shardCompressor.Close(); err != nil {
			return nil, fmt.Errorf("close compressor: %w", err)
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek shard file for hash: %w", err)
		}
		buf := make([]byte, DefaultChunkSize)
		if _, err := io.CopyBuffer(shardHash, out, buf); err != nil {
			return nil, fmt.Errorf("hash compressed shard: %w", err)
		}
		stat, _ := out.Stat()
		shardFileSize = stat.Size()
	}

	shardChecksum := fmt.Sprintf("%x", shardHash.Sum(nil))
	printPackResult(outputPath, shardFileSize, shardChecksum, len(segInfos))
	return &PackResult{
		Path: outputPath, Size: shardFileSize, Checksum: shardChecksum,
		Segments: len(segInfos), SegmentInfos: segInfos,
	}, nil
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
