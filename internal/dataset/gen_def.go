package dataset

import "fmt"

// GenerateShardDefs groups files into bin shards based on shard_max_bytes.
// It is kept for callers that use the default bin split behavior.
func GenerateShardDefs(files []*File, shardMaxBytes int64, datasetID int) []ShardDef {
	defs, _ := GenerateShardDefsForFormat(files, shardMaxBytes, datasetID, "bin")
	return defs
}

// GenerateShardDefsForFormat groups files into shards based on shard_max_bytes.
// Files are kept in order. For bin, ordinary files are never split: a file that
// does not fit starts a new shard and may leave the current shard underfilled.
// Only files larger than shardMaxBytes are split, starting on a fresh shard and
// into chunks of at most shardMaxBytes. For tar/iso, files are never split; a
// file larger than shardMaxBytes is rejected before the dataset is created.
func GenerateShardDefsForFormat(files []*File, shardMaxBytes int64, datasetID int, format string) ([]ShardDef, error) {
	splitFiles := format == "" || format == "bin"
	var shards []ShardDef
	var current ShardDef
	var currentSize int64

	emit := func() {
		if len(current.Segments) > 0 {
			current.DatasetID = datasetID
			shards = append(shards, current)
			current = ShardDef{}
			currentSize = 0
		}
	}

	for _, f := range files {
		if !splitFiles {
			if shardMaxBytes > 0 && f.FileSize > shardMaxBytes {
				return nil, fmt.Errorf("%s file %q size %d exceeds shard_max_bytes %d; %s cannot split files",
					format, f.FilePath, f.FileSize, shardMaxBytes, format)
			}
			if shardMaxBytes > 0 && currentSize > 0 && currentSize+f.FileSize > shardMaxBytes {
				emit()
			}
			current.Segments = append(current.Segments, SegmentDesc{
				FilePath:    f.FilePath,
				FileSize:    f.FileSize,
				FileOffset:  0,
				SegmentSize: f.FileSize,
				FileID:      0,
			})
			currentSize += f.FileSize
			continue
		}

		// 文件不超过 maxBytes：整体处理；放不下就关闭当前 shard，允许未填满。
		if shardMaxBytes <= 0 || f.FileSize <= shardMaxBytes {
			if shardMaxBytes > 0 && currentSize > 0 && currentSize+f.FileSize > shardMaxBytes {
				emit()
			}
			current.Segments = append(current.Segments, SegmentDesc{
				FilePath:    f.FilePath,
				FileSize:    f.FileSize,
				FileOffset:  0,
				SegmentSize: f.FileSize,
				FileID:      0, // caller should resolve FileID
			})
			currentSize += f.FileSize
			continue
		}

		// 文件超过 shardMaxBytes：先关闭当前 shard，再从新 shard 开始切分。
		if currentSize > 0 {
			emit()
		}
		remaining := f.FileSize
		offset := int64(0)
		for remaining > 0 {
			chunk := min(remaining, shardMaxBytes)
			current.Segments = append(current.Segments, SegmentDesc{
				FilePath:    f.FilePath,
				FileSize:    f.FileSize,
				FileOffset:  offset,
				SegmentSize: chunk,
				FileID:      0, // caller should resolve FileID
			})
			currentSize += chunk
			remaining -= chunk
			offset += chunk

			if currentSize >= shardMaxBytes {
				emit()
			}
		}
	}
	emit()

	for i := range shards {
		shards[i].Seq = i
	}

	return shards, nil
}
