package shard

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/checksum"
	"github.com/kaichao/gopkg/errors"
	"github.com/kdomanski/iso9660"
)

func makeIso(cfg MakeConfig, segs []SegmentDef, outputPath string) (*MakeResult, error) {
	isSegmentCompress, isShardCompress, isXZ := parseCompressMode(cfg.Compress)

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, errors.WrapE(err, "create output directory")
	}

	var segInfos []rawSegmentInfo
	shardHash := checksum.New()

	w, err := iso9660.NewWriter()
	if err != nil {
		return nil, errors.WrapE(err, "create iso writer")
	}
	defer w.Cleanup()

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

		writeData := rawData
		var csize int64
		if isSegmentCompress {
			writeData, err = CompressBytes(rawData, isXZ)
			if err != nil {
				return nil, errors.WrapE(err, "compress segment", "path", seg.Path)
			}
			csize = int64(len(writeData))
		}

		if err := w.AddFile(bytes.NewReader(writeData), seg.Path); err != nil {
			return nil, errors.WrapE(err, "add file to iso", "path", seg.Path)
		}

		segInfos = append(segInfos, rawSegmentInfo{
			size:       int64(len(rawData)),
			csize:      csize,
			fileID:     fileID,
			fileOffset: seg.Offset,
			fileSize:   dbSize,
		})
	}

	var isoBuf bytes.Buffer
	if err := w.WriteTo(&isoBuf, "PACKFS"); err != nil {
		return nil, errors.WrapE(err, "write iso")
	}

	isoData := isoBuf.Bytes()
	var shardFileSize int64

	out, err := os.Create(outputPath)
	if err != nil {
		return nil, errors.WrapE(err, "create shard file", "path", outputPath)
	}
	defer out.Close()

	if isShardCompress {
		compressed, err := CompressBytes(isoData, isXZ)
		if err != nil {
			return nil, errors.WrapE(err, "compress shard")
		}
		if _, err := out.Write(compressed); err != nil {
			return nil, errors.WrapE(err, "write compressed shard")
		}
		shardHash.Write(compressed)
		shardFileSize = int64(len(compressed))
	} else {
		if _, err := out.Write(isoData); err != nil {
			return nil, errors.WrapE(err, "write shard")
		}
		shardHash.Write(isoData)
		shardFileSize = int64(len(isoData))
	}

	shardChecksum := fmt.Sprintf("%x", shardHash.Sum(nil))
	infos := makeSegmentInfos(segInfos)

	fmt.Fprintf(os.Stderr, "created shard %s (%d bytes, checksum=%s, %d segments)\n", outputPath, shardFileSize, shardChecksum, len(segInfos))
	return &MakeResult{Path: outputPath, Size: shardFileSize, Checksum: shardChecksum,
		Segments: len(segInfos), SegmentInfos: infos}, nil
}
