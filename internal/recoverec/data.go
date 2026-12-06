package recoverec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DataOptions controls data-plane recovery without metadata writes.
type DataOptions struct {
	ArcsetID  int64
	ShardFile string
	Group     *int
	Stripe    *int
	Pos       *int
	Target    string // data | ec | all
	ChunkSize int
	OutputDir string
	IOMode    string // stream / legacy
}

// DataResult is the recovered shard metadata.
type DataResult struct {
	Shard    shardmeta.ShardRecord
	Replicas []shardmeta.ReplicaRecord
}

// RunData reconstructs one missing shard and returns metadata only.
func RunData(ctx context.Context, pool *pgxpool.Pool, opts DataOptions) (*DataResult, error) {
	if opts.Target == "" {
		opts.Target = "all"
	}
	if opts.Target != "data" && opts.Target != "ec" && opts.Target != "all" {
		return nil, fmt.Errorf("target must be data, ec, or all")
	}
	if opts.ChunkSize == 0 {
		opts.ChunkSize = ec.DefaultChunkSize
	}
	if err := ec.ValidateChunkSize(opts.ChunkSize); err != nil {
		return nil, err
	}
	ioMode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return nil, err
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByID(ctx, opts.ArcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	m, err := parseMeta(a.Metadata)
	if err != nil {
		return nil, err
	}
	if m.m == 0 {
		return nil, fmt.Errorf("arcset has no EC (m=0)")
	}

	lost, err := findLostShard(ctx, store, a, opts)
	if err != nil {
		return nil, err
	}
	if lost.GroupNo == nil || lost.StripeSeq == nil || lost.Pos == nil || lost.Partition == nil {
		return nil, fmt.Errorf("shard %s has no stripe placement", lost.FilePath)
	}
	if opts.Target == "data" && lost.Type != "DATA" {
		return nil, fmt.Errorf("--target=data only recovers DATA shards")
	}
	if opts.Target == "ec" && lost.Type == "DATA" {
		return nil, fmt.Errorf("--target=ec does not recover DATA shards")
	}
	if lost.Pos == nil || *lost.Pos < 0 || *lost.Pos >= m.k+m.m {
		return nil, fmt.Errorf("shard position out of range")
	}

	rows, err := store.ListShards(ctx, opts.ArcsetID)
	if err != nil {
		return nil, err
	}
	posRows := map[int]*arcset.ShardRow{}
	var padded int64
	for _, row := range rows {
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			continue
		}
		if *row.GroupNo != *lost.GroupNo || *row.StripeSeq != *lost.StripeSeq {
			continue
		}
		posRows[*row.Pos] = row
		if n := metaInt64(row.Metadata, "padded_size"); n > padded {
			padded = n
		}
		if row.Type == "EC" && row.FileSize > padded {
			padded = row.FileSize
		}
	}
	if padded <= 0 {
		return nil, fmt.Errorf("stripe has no padded_size metadata")
	}

	resolved, err := location.ResolveArcset(ctx, pool, opts.ArcsetID, location.Filter{})
	if err != nil {
		return nil, err
	}
	available := map[string]string{}
	for _, sh := range resolved {
		if path := firstAvailable(sh); path != "" {
			available[placementKey(sh.GroupNo, sh.StripeSeq, sh.Pos)] = path
		}
	}

	outputRoot := opts.OutputDir
	if outputRoot == "" {
		outputRoot = a.CurrentPath
	}
	outputRoot, err = filepath.Abs(outputRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve output root: %w", err)
	}
	lostPath := filepath.Join(outputRoot, lost.FilePath)

	files := make([]ec.StreamFile, m.k+m.m)
	originalSizes := make([]int64, m.k)
	for pos := 0; pos < m.k+m.m; pos++ {
		row := posRows[pos]
		path := ""
		typ := byte('D')
		size := int64(0)
		if pos >= m.k {
			typ = 'E'
		}
		if row != nil {
			switch row.Type {
			case "DATA":
				typ = 'D'
				size = metaInt64(row.Metadata, "original_size")
				if size == 0 {
					size = row.FileSize
				}
			case "EC":
				typ = 'E'
				size = row.FileSize
			case "PAD":
				typ = 'P'
			}
		} else if pos < m.k {
			typ = 'P'
		}
		if row != nil && row.ID == lost.ID {
			path = lostPath
		} else {
			path = available[placementKey(*lost.GroupNo, *lost.StripeSeq, pos)]
			if path == "" && row != nil {
				return nil, fmt.Errorf("NEED_STAGE: shard %s at pos %d has no available replica",
					row.FilePath, pos)
			}
		}
		if path == "" {
			return nil, fmt.Errorf("stripe group=%d seq=%d pos=%d has no source path",
				*lost.GroupNo, *lost.StripeSeq, pos)
		}
		if pos < m.k {
			originalSizes[pos] = size
		}
		files[pos] = ec.StreamFile{Path: path, Size: size, Type: typ}
	}

	// target=data/ec produce a single output, so read only k survivors.
	// legacy and target=all keep the previous all-available-survivor path.
	var sum string
	if !ioMode.IsLegacy() && (opts.Target == "data" || opts.Target == "ec") {
		survivors := minimalSurvivors(files, *lost.Pos, m.k)
		if len(survivors) < m.k {
			return nil, fmt.Errorf("need at least %d available survivors, got %d", m.k, len(survivors))
		}
		expected := map[int]string{}
		if lost.SHA256 != nil && *lost.SHA256 != "" {
			expected[*lost.Pos] = *lost.SHA256
		}
		sums, err := ec.ReconstructStripeStreamingHashedSelected(
			survivors,
			[]ec.PositionedFile{{Pos: *lost.Pos, File: files[*lost.Pos]}},
			m.k, m.m, padded, opts.ChunkSize, expected)
		if err != nil {
			return nil, err
		}
		sum = sums[*lost.Pos]
		if sum == "" {
			return nil, fmt.Errorf("recovered shard has no SHA-256")
		}
	} else if ioMode.IsLegacy() {
		if err := ec.ReconstructStripeStreaming(files, originalSizes, m.k, m.m,
			padded, opts.ChunkSize, opts.Target); err != nil {
			return nil, err
		}
		sum, err = ec.SHA256File(lostPath)
		if err != nil {
			return nil, err
		}
		if lost.Type == "DATA" && lost.SHA256 != nil && sum != *lost.SHA256 {
			return nil, fmt.Errorf("recovered DATA shard checksum mismatch")
		}
	} else {
		expected := map[int]string{}
		if lost.SHA256 != nil && *lost.SHA256 != "" {
			expected[*lost.Pos] = *lost.SHA256
		}
		sums, err := ec.ReconstructStripeStreamingHashed(files, originalSizes, m.k, m.m,
			padded, opts.ChunkSize, opts.Target, expected)
		if err != nil {
			return nil, err
		}
		sum = sums[*lost.Pos]
		if sum == "" {
			return nil, fmt.Errorf("recovered shard has no SHA-256")
		}
	}
	if opts.Target == "all" {
		ok, err := ec.VerifyStripeStreaming(files, m.k, m.m, padded, opts.ChunkSize)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("stripe verification failed after recovery")
		}
	}

	info, err := os.Stat(lostPath)
	if err != nil {
		return nil, err
	}
	rec := shardmeta.ShardRecord{
		ArcsetID: opts.ArcsetID, Type: lost.Type, LogicalPath: lost.FilePath,
		GroupNo: *lost.GroupNo, StripeSeq: *lost.StripeSeq, Pos: *lost.Pos,
		Partition: *lost.Partition, FileSize: info.Size(), SHA256: sum,
		PaddedSize: padded,
	}
	if *lost.Pos < m.k {
		rec.OriginalSize = originalSizes[*lost.Pos]
	}
	if lost.DatasetRef != nil {
		ref, err := store.FindDatasetRefByID(ctx, *lost.DatasetRef)
		if err == nil && ref != nil {
			rec.DatasetUID = ref.UID
		}
	}
	if lost.DatasetKey != nil {
		rec.DatasetKey = *lost.DatasetKey
	}
	if lost.Seq != nil {
		rec.DatasetSeq = *lost.Seq
	}
	return &DataResult{
		Shard: rec,
		Replicas: []shardmeta.ReplicaRecord{{
			ArcsetID: opts.ArcsetID, Partition: rec.Partition, StripeSeq: rec.StripeSeq,
			Pos: rec.Pos, Kind: "global", Root: outputRoot, RelPath: rec.LogicalPath,
			State: "online",
		}},
	}, nil
}

// minimalSurvivors returns exactly k available shards, preferring DATA
// positions. DATA positions come first in files, so a lost DATA shard selects
// the other DATA shards plus the first EC shard; a lost EC shard selects k DATA.
func minimalSurvivors(files []ec.StreamFile, lostPos, k int) []ec.PositionedFile {
	out := make([]ec.PositionedFile, 0, k)
	for pos, sf := range files {
		if pos == lostPos || sf.Path == "" {
			continue
		}
		out = append(out, ec.PositionedFile{Pos: pos, File: sf})
		if len(out) == k {
			break
		}
	}
	return out
}

func findLostShard(ctx context.Context, store *arcset.PGStore, a *arcset.Arcset,
	opts DataOptions) (*arcset.ShardRow, error) {
	if opts.ShardFile != "" {
		lostPath := normalizePath(a.CurrentPath, opts.ShardFile)
		row, err := store.FindShardByPath(ctx, opts.ArcsetID, lostPath)
		if err != nil {
			return nil, err
		}
		if row == nil {
			return nil, fmt.Errorf("shard %s not found in arcset", lostPath)
		}
		return row, nil
	}
	if opts.Group == nil || opts.Stripe == nil || opts.Pos == nil {
		return nil, fmt.Errorf("specify --shard-file or --group --stripe-seq --pos")
	}
	// Group is needed to disambiguate partitions; scan shards instead.
	rows, err := store.ListShards(ctx, opts.ArcsetID)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.GroupNo != nil && r.StripeSeq != nil && r.Pos != nil &&
			*r.GroupNo == *opts.Group && *r.StripeSeq == *opts.Stripe && *r.Pos == *opts.Pos {
			return r, nil
		}
	}
	return nil, fmt.Errorf("shard not found at group=%d stripe=%d pos=%d",
		*opts.Group, *opts.Stripe, *opts.Pos)
}

func firstAvailable(sh location.ShardPath) string {
	for _, r := range sh.Replicas {
		if r.Available {
			return r.Path
		}
	}
	return ""
}

func placementKey(group, stripe, pos int) string {
	return fmt.Sprintf("%d/%d/%d", group, stripe, pos)
}
