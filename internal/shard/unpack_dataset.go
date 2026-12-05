package shard

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kaichao/gopkg/errors"
)

// DatasetUnpackStore lists dataset shards and their segments for unpacking.
type DatasetUnpackStore interface {
	FindByDataset(ctx context.Context, datasetID int) ([]*Shard, error)
	ListUnpackInfo(ctx context.Context, shardID int) ([]UnpackInfo, error)
}

// UnpackDataset extracts all files of one dataset. Bin datasets may store a
// large file across multiple shards; segments are ordered by file_offset when
// available, with append order as a fallback for old metadata.
func unpackDatasetLegacy(ctx context.Context, store DatasetUnpackStore, datasetID int,
	shardRoot, targetRoot, compress, format string) (int, error) {
	if format == "" {
		format = "bin"
	}
	if err := ValidateFormat(format); err != nil {
		return 0, err
	}
	if err := ValidateCompress(compress); err != nil {
		return 0, err
	}

	shards, err := store.FindByDataset(ctx, datasetID)
	if err != nil {
		return 0, errors.WrapE(err, "list dataset shards", "dataset_id", datasetID)
	}

	if format != "bin" {
		total := 0
		for _, sh := range shards {
			n, err := unpackShardFileLegacy(ctx, store, sh.ID,
				filepath.Join(shardRoot, sh.FilePath), targetRoot, compress, format)
			if err != nil {
				return total, errors.WrapE(err, "unpack shard", "path", sh.FilePath)
			}
			total += n
		}
		return total, nil
	}

	isShardCompress := compress == "zstd" || compress == "xz"
	isSegmentCompress := compress == "segment:zstd" || compress == "segment:xz"
	isXZ := compress == "xz" || compress == "segment:xz"

	shardInfos := make(map[int][]UnpackInfo, len(shards))
	hasFileOffset := map[string]bool{}
	for _, sh := range shards {
		infos, err := store.ListUnpackInfo(ctx, sh.ID)
		if err != nil {
			return 0, errors.WrapE(err, "list unpack info", "shard_id", sh.ID)
		}
		shardInfos[sh.ID] = infos
		for _, info := range infos {
			if info.FileOffset > 0 {
				hasFileOffset[info.FilePath] = true
			}
		}
	}

	created := map[string]bool{}
	for _, sh := range shards {
		src, err := os.ReadFile(filepath.Join(shardRoot, sh.FilePath))
		if err != nil {
			return len(created), errors.WrapE(err, "open shard file", "path", sh.FilePath)
		}
		data := src
		if isShardCompress {
			data, err = DecompressAll(src, isXZ)
			if err != nil {
				return len(created), errors.WrapE(err, "decompress shard", "path", sh.FilePath)
			}
		}

		for _, info := range shardInfos[sh.ID] {
			content, err := unpackSegmentBytes(data, src, info, isShardCompress, isSegmentCompress, isXZ)
			if err != nil {
				return len(created), errors.WrapE(err, "read segment", "file", info.FilePath)
			}

			outPath, err := safeJoin(targetRoot, info.FilePath)
			if err != nil {
				return len(created), err
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
				return len(created), err
			}

			flags := os.O_WRONLY
			if !created[info.FilePath] {
				flags |= os.O_CREATE | os.O_TRUNC
			}
			f, err := os.OpenFile(outPath, flags, 0644)
			if err != nil {
				return len(created), errors.WrapE(err, "open output file", "path", outPath)
			}
			if hasFileOffset[info.FilePath] {
				_, err = f.WriteAt(content, info.FileOffset)
			} else {
				_, err = f.Seek(0, io.SeekEnd)
				if err == nil {
					_, err = f.Write(content)
				}
			}
			closeErr := f.Close()
			if err != nil {
				return len(created), errors.WrapE(err, "write output file", "path", outPath)
			}
			if closeErr != nil {
				return len(created), errors.WrapE(closeErr, "close output file", "path", outPath)
			}
			created[info.FilePath] = true
		}
	}
	return len(created), nil
}

func unpackSegmentBytes(shardData, rawShard []byte, info UnpackInfo,
	isShardCompress, isSegmentCompress, isXZ bool) ([]byte, error) {
	if info.Offset < 0 || info.Size < 0 || info.Csize < 0 {
		return nil, fmt.Errorf("invalid segment range offset=%d size=%d csize=%d",
			info.Offset, info.Size, info.Csize)
	}

	if isShardCompress {
		end := info.Offset + info.Size
		if end > int64(len(shardData)) {
			return nil, fmt.Errorf("segment out of range: offset=%d size=%d shard_size=%d",
				info.Offset, info.Size, len(shardData))
		}
		return shardData[info.Offset:end], nil
	}

	size := info.Size
	if isSegmentCompress && info.Csize > 0 {
		size = info.Csize
	}
	end := info.Offset + size
	if end > int64(len(rawShard)) {
		return nil, fmt.Errorf("segment out of range: offset=%d size=%d shard_size=%d",
			info.Offset, size, len(rawShard))
	}
	if isSegmentCompress && info.Csize > 0 {
		return DecompressAll(rawShard[info.Offset:end], isXZ)
	}
	return rawShard[info.Offset:end], nil
}
