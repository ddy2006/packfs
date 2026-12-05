package shardio

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// packBinStream writes the same bin layout as packBinLegacy, but reads and
// writes one fixed-size chunk at a time and hashes bytes on the write path.
func packBinStream(cfg PackConfig, segs []Segment, outputPath string) (*PackResult, error) {
	isSegmentCompress, isShardCompress, isXZ := ParseCompressMode(cfg.Compress)
	chunkSize := NormalizeChunkSize(cfg.ChunkSize)

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}

	out, err := NewAtomicWriter(outputPath, 0644)
	if err != nil {
		return nil, fmt.Errorf("create shard file %s: %w", outputPath, err)
	}
	defer out.Abort()

	var shardCompressor io.WriteCloser
	if isShardCompress {
		shardCompressor, err = NewCompressor(out, isXZ)
		if err != nil {
			return nil, err
		}
	}

	pool := NewBufferPool(chunkSize)
	buf := pool.Get()
	defer pool.Put(buf)

	var segInfos []SegmentInfo
	var outputBytes int64 // bytes written to out (compressed for shard mode)
	var rawBytes int64    // logical bytes before shard compression
	for _, seg := range segs {
		srcPath := sourcePath(cfg.SourceRoot, seg.Path)
		f, err := os.Open(srcPath)
		if err != nil {
			return nil, fmt.Errorf("open source file %s: %w", seg.Path, err)
		}

		offset := outputBytes
		if isShardCompress {
			offset = rawBytes
		}
		csize := int64(0)
		var written int64

		switch {
		case isSegmentCompress:
			before := out.N()
			segCompressor, cerr := NewCompressor(out, isXZ)
			if cerr != nil {
				_ = f.Close()
				return nil, cerr
			}
			n, cerr := CopyRange(segCompressor, f, seg.Offset, seg.Size, buf)
			if cerr == nil {
				cerr = segCompressor.Close()
			} else {
				_ = segCompressor.Close()
			}
			written = n
			if cerr != nil {
				_ = f.Close()
				return nil, fmt.Errorf("compress segment %s: %w", seg.Path, cerr)
			}
			csize = out.N() - before
		case isShardCompress:
			n, cerr := CopyRange(shardCompressor, f, seg.Offset, seg.Size, buf)
			written = n
			if cerr != nil {
				_ = f.Close()
				return nil, fmt.Errorf("read source file %s: %w", seg.Path, cerr)
			}
			rawBytes += written
			offset = rawBytes - written
		default:
			n, cerr := CopyRange(out, f, seg.Offset, seg.Size, buf)
			written = n
			if cerr != nil {
				_ = f.Close()
				return nil, fmt.Errorf("read/write source file %s: %w", seg.Path, cerr)
			}
		}
		_ = f.Close()

		if !isShardCompress {
			outputBytes = out.N()
		}
		segInfos = append(segInfos, SegmentInfo{
			Offset:     offset,
			Size:       written,
			Csize:      csize,
			FileID:     seg.FileID,
			FileOffset: seg.Offset,
			FileSize:   seg.FileSize,
		})
	}

	if isShardCompress {
		if err := shardCompressor.Close(); err != nil {
			return nil, fmt.Errorf("close compressor: %w", err)
		}
	}

	shardFileSize := out.N()
	shardChecksum := out.Hash()
	if err := out.Commit(); err != nil {
		return nil, fmt.Errorf("commit shard file: %w", err)
	}

	printPackResult(outputPath, shardFileSize, shardChecksum, len(segInfos))
	return &PackResult{
		Path: outputPath, Size: shardFileSize, Checksum: shardChecksum,
		Segments: len(segInfos), SegmentInfos: segInfos,
	}, nil
}
