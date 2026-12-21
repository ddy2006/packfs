package datasetops

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/shard"
)

type planSegment struct {
	FilePath string
	Offset   int64
	Size     int64
}

type planShard struct {
	Name     string
	Segments []planSegment
}

type fileInterval struct {
	start int64
	end   int64
}

// parsePlanFile parses plan.tsv and validates it against the scanned files.
func parsePlanFile(path string, files []*dataset.File, format string, shardMaxBytes int64) ([]planShard, error) {
	if format == "" {
		format = "bin"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open plan file: %w", err)
	}
	defer f.Close()

	fileSizes := make(map[string]int64, len(files))
	for _, file := range files {
		fileSizes[file.FilePath] = file.FileSize
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024), 1<<20)

	versionSeen := false
	headerSeen := false
	var shards []planShard
	indexByName := make(map[string]int)
	lineNo := 0

	for scanner.Scan() {
		lineNo++
		line := strings.TrimSuffix(scanner.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if trimmed == "# packfs-plan v1" {
				versionSeen = true
			}
			continue
		}
		if !headerSeen {
			if line != "shard_name\tfile_path\toffset\tsize" {
				return nil, fmt.Errorf("plan line %d: invalid header %q", lineNo, line)
			}
			headerSeen = true
			continue
		}

		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			return nil, fmt.Errorf("plan line %d: want 4 tab-separated columns, got %d", lineNo, len(fields))
		}
		name := fields[0]
		filePath := fields[1]
		offset, err := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("plan line %d: invalid offset %q", lineNo, fields[2])
		}
		size, err := strconv.ParseInt(strings.TrimSpace(fields[3]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("plan line %d: invalid size %q", lineNo, fields[3])
		}
		idx, ok := indexByName[name]
		if !ok {
			idx = len(shards)
			indexByName[name] = idx
			shards = append(shards, planShard{Name: name})
		} else if idx != len(shards)-1 {
			return nil, fmt.Errorf("plan line %d: shard %q appears non-contiguously", lineNo, name)
		}
		shards[idx].Segments = append(shards[idx].Segments, planSegment{
			FilePath: filePath,
			Offset:   offset,
			Size:     size,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read plan file: %w", err)
	}
	if !versionSeen {
		return nil, fmt.Errorf("plan file is missing '# packfs-plan v1'")
	}
	if !headerSeen {
		return nil, fmt.Errorf("plan file is missing the header")
	}
	if len(shards) == 0 {
		return nil, fmt.Errorf("plan file contains no shard rows")
	}

	intervals := make(map[string][]fileInterval, len(fileSizes))
	for i := range shards {
		sh := &shards[i]
		if err := validateShardName(sh.Name); err != nil {
			return nil, err
		}
		seenSegments := make(map[string]bool, len(sh.Segments))
		var shardSize int64
		for _, seg := range sh.Segments {
			if err := validatePlanPath(seg.FilePath); err != nil {
				return nil, fmt.Errorf("shard %q: %w", sh.Name, err)
			}
			fileSize, ok := fileSizes[seg.FilePath]
			if !ok {
				return nil, fmt.Errorf("shard %q: file %q is not in the dataset scan", sh.Name, seg.FilePath)
			}
			if seg.Offset < 0 || seg.Size < 0 {
				return nil, fmt.Errorf("shard %q: file %q has negative offset/size", sh.Name, seg.FilePath)
			}
			effectiveSize := seg.Size
			if effectiveSize == 0 {
				if seg.Offset != 0 {
					return nil, fmt.Errorf("shard %q: file %q has offset > 0 but size 0", sh.Name, seg.FilePath)
				}
				effectiveSize = fileSize
			}
			if seg.Offset > fileSize || effectiveSize > fileSize-seg.Offset {
				return nil, fmt.Errorf("shard %q: file %q offset+size exceeds file size %d",
					sh.Name, seg.FilePath, fileSize)
			}
			if format != "bin" {
				if seg.Offset != 0 {
					return nil, fmt.Errorf("shard %q: %s does not support split segments (file %q offset %d)",
						sh.Name, format, seg.FilePath, seg.Offset)
				}
				if seg.Size > 0 && seg.Size != fileSize {
					return nil, fmt.Errorf("shard %q: %s does not support partial file segments (file %q size %d file_size %d)",
						sh.Name, format, seg.FilePath, seg.Size, fileSize)
				}
			}
			if shardMaxBytes > 0 {
				if effectiveSize > shardMaxBytes-shardSize {
					return nil, fmt.Errorf("shard %q planned size exceeds shard_max_bytes %d",
						sh.Name, shardMaxBytes)
				}
				shardSize += effectiveSize
			}
			key := fmt.Sprintf("%s\x00%d\x00%d", seg.FilePath, seg.Offset, effectiveSize)
			if seenSegments[key] {
				return nil, fmt.Errorf("shard %q: duplicate segment (%s, %d, %d)",
					sh.Name, seg.FilePath, seg.Offset, effectiveSize)
			}
			seenSegments[key] = true
			intervals[seg.FilePath] = append(intervals[seg.FilePath], fileInterval{
				start: seg.Offset,
				end:   seg.Offset + effectiveSize,
			})
		}
	}

	for filePath, fileSize := range fileSizes {
		list := intervals[filePath]
		if len(list) == 0 {
			return nil, fmt.Errorf("plan does not cover file %q", filePath)
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].start == list[j].start {
				return list[i].end < list[j].end
			}
			return list[i].start < list[j].start
		})
		var cursor int64
		for _, iv := range list {
			if iv.start > cursor {
				return nil, fmt.Errorf("plan leaves a gap in file %q: [%d,%d)", filePath, cursor, iv.start)
			}
			if iv.start < cursor {
				return nil, fmt.Errorf("plan overlaps file %q at %d", filePath, iv.start)
			}
			if iv.end > cursor {
				cursor = iv.end
			}
		}
		if cursor != fileSize {
			return nil, fmt.Errorf("plan covers %d of %d bytes for file %q", cursor, fileSize, filePath)
		}
	}
	return shards, nil
}

func validateShardName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) ||
		filepath.Base(name) != name {
		return fmt.Errorf("invalid shard name %q", name)
	}
	return nil
}

func validatePlanPath(filePath string) error {
	if filePath == "" || filepath.IsAbs(filePath) {
		return fmt.Errorf("invalid file path %q", filePath)
	}
	clean := filepath.Clean(filePath)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid file path %q", filePath)
	}
	if clean != filePath {
		return fmt.Errorf("file path %q is not clean", filePath)
	}
	return nil
}

// planShardsFromPlan writes a previously validated plan into dataset SQLite.
func planShardsFromPlan(ctx context.Context, dsDB *sql.DB, store *dataset.DatasetStore,
	ds *dataset.Dataset, plan []planShard, scan *dataset.ScanResult) (int, error) {
	fileIDs, err := store.FileIDsByPath(ctx, ds.ID)
	if err != nil {
		return 0, fmt.Errorf("resolve file ids: %w", err)
	}
	fileSizes := make(map[string]int64, len(scan.Files))
	for _, file := range scan.Files {
		fileSizes[file.FilePath] = file.FileSize
	}

	shardStore := shard.NewDatasetStore(dsDB)
	for i, planShard := range plan {
		sh := &shard.Shard{
			Seq:      i,
			FilePath: planShard.Name,
			State:    "planned",
			Type:     "DATA",
			Dataset:  sql.NullInt64{Int64: int64(ds.ID), Valid: true},
		}
		if err := shardStore.CreateShard(ctx, sh); err != nil {
			return 0, fmt.Errorf("plan shard %d: %w", i, err)
		}

		segs := make([]*shard.Segment, 0, len(planShard.Segments))
		for _, seg := range planShard.Segments {
			fileID, ok := fileIDs[seg.FilePath]
			if !ok {
				return 0, fmt.Errorf("shard %q: file %q not found", planShard.Name, seg.FilePath)
			}
			fileSize := fileSizes[seg.FilePath]
			size := seg.Size
			if size == 0 {
				size = fileSize
			}
			segs = append(segs, &shard.Segment{
				Size:       size,
				File:       fileID,
				FileOffset: seg.Offset,
				FileSize:   fileSize,
			})
		}
		if err := shardStore.ReplaceSegments(ctx, sh.ID, segs); err != nil {
			return 0, fmt.Errorf("plan segments for shard %d: %w", i, err)
		}
	}

	if ds.Metadata == nil {
		ds.Metadata = map[string]any{}
	}
	ds.Metadata["shard_count"] = len(plan)
	if err := store.UpdateMetadata(ctx, ds.ID, ds.Metadata); err != nil {
		return 0, fmt.Errorf("update shard_count: %w", err)
	}
	return len(plan), nil
}
