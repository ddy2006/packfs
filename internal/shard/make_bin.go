package shard

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kaichao/gopkg/errors"
)

func makeBin(cfg MakeConfig, segs []SegmentDef, outputPath string) (*MakeResult, error) {
	isSegmentCompress, isShardCompress, isXZ := parseCompressMode(cfg.Compress)

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, errors.WrapE(err, "create output directory")
	}

	out, err := os.Create(outputPath)
	if err != nil {
		return nil, errors.WrapE(err, "create shard file", "path", outputPath)
	}
	defer out.Close()

	var segInfos []rawSegmentInfo
	var totalSize int64
	shardHash := sha256.New()

	var shardCompressor io.WriteCloser
	if isShardCompress {
		shardCompressor, err = NewCompressor(out, isXZ)
		if err != nil {
			return nil, err
		}
	}

	for _, seg := range segs {
		srcPath := seg.Path
		if !filepath.IsAbs(srcPath) {
			srcPath = filepath.Join(cfg.SourceRoot, seg.Path)
		}

		fileID, dbSize := seg.FileID, seg.FileSize
		if err := validateSegmentForFormat(cfg.Format, seg, dbSize); err != nil {
			return nil, errors.WrapE(err, "validate segment", "path", seg.Path)
		}

		f, err := os.Open(srcPath)
		if err != nil {
			return nil, errors.WrapE(err, "open source file", "path", seg.Path)
		}

		rawData, err := readSourceSegment(f, seg.Offset, seg.Size)
		f.Close()
		if err != nil {
			return nil, errors.WrapE(err, "read source file", "path", seg.Path)
		}

		offset := totalSize
		writeData := rawData
		var csize int64

		if isSegmentCompress {
			writeData, err = CompressBytes(rawData, isXZ)
			if err != nil {
				return nil, errors.WrapE(err, "compress segment", "path", seg.Path)
			}
			csize = int64(len(writeData))
		}

		if isShardCompress {
			shardCompressor.Write(rawData)
			totalSize += int64(len(rawData))
		} else {
			out.Write(writeData)
			shardHash.Write(writeData)
			totalSize += int64(len(writeData))
		}

		segInfos = append(segInfos, rawSegmentInfo{
			offset:     offset,
			size:       int64(len(rawData)),
			csize:      csize,
			fileID:     fileID,
			fileOffset: seg.Offset,
			fileSize:   dbSize,
		})
	}

	shardFileSize := totalSize
	if isShardCompress {
		if err := shardCompressor.Close(); err != nil {
			return nil, errors.WrapE(err, "close compressor")
		}
		if _, err := out.Seek(0, io.SeekStart); err != nil {
			return nil, errors.WrapE(err, "seek shard file for hash")
		}
		if _, err := io.Copy(shardHash, out); err != nil {
			return nil, errors.WrapE(err, "hash compressed shard")
		}
		stat, _ := out.Stat()
		shardFileSize = stat.Size()
	}

	shardChecksum := fmt.Sprintf("%x", shardHash.Sum(nil))
	infos := makeSegmentInfos(segInfos)

	fmt.Fprintf(os.Stderr, "created shard %s (%d bytes, sha256=%s, %d segments)\n", outputPath, shardFileSize, shardChecksum, len(segInfos))
	return &MakeResult{Path: outputPath, Size: shardFileSize, Checksum: shardChecksum,
		Segments: len(segInfos), SegmentInfos: infos}, nil
}
