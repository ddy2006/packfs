package recoverec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/ddy2006/packfs/internal/shardverify"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StripeOptions selects one stripe and DATA-only recovery.
type StripeOptions struct {
	ArcsetID  int64
	Group     int
	StripeSeq int
	ChunkSize int
	OutputDir string
}

// Survivor is one valid shard used for reconstruction.
type Survivor struct {
	Pos  int    `json:"pos"`
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// StripeResult is the recovered DATA metadata for one stripe.
type StripeResult struct {
	ArcsetID  int64                     `json:"arcset_id"`
	Group     int                       `json:"group"`
	StripeSeq int                       `json:"stripe_seq"`
	Survivors []Survivor                `json:"survivors"`
	Recovered []shardmeta.ShardRecord   `json:"-"`
	Replicas  []shardmeta.ReplicaRecord `json:"-"`
}

// RunStripe verifies the stripe, selects k valid survivors, and rebuilds every
// invalid DATA shard in one reconstruction pass. It does not write PG metadata.
func RunStripe(ctx context.Context, pool *pgxpool.Pool, opts StripeOptions) (*StripeResult, error) {
	if opts.ArcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	if opts.Group < 0 || opts.StripeSeq < 0 {
		return nil, fmt.Errorf("group and stripe-seq must be non-negative")
	}
	if opts.ChunkSize == 0 {
		opts.ChunkSize = ec.DefaultChunkSize
	}
	if err := ec.ValidateChunkSize(opts.ChunkSize); err != nil {
		return nil, err
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, opts.ArcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	meta, err := parseMeta(a.Metadata)
	if err != nil {
		return nil, err
	}
	if meta.m == 0 {
		return nil, fmt.Errorf("arcset has no EC (m=0)")
	}
	st, err := store.FindStripe(ctx, opts.ArcsetID, opts.Group, opts.StripeSeq)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("stripe group=%d seq=%d not found", opts.Group, opts.StripeSeq)
	}
	if !st.Full(meta.k) {
		return nil, fmt.Errorf("stripe group=%d seq=%d has %d DATA/PAD positions, want %d",
			opts.Group, opts.StripeSeq, st.DataCount+st.PadCount, meta.k)
	}
	if st.PaddedSize <= 0 {
		return nil, fmt.Errorf("stripe group=%d seq=%d has no padded_size", opts.Group, opts.StripeSeq)
	}
	rows, err := store.ListStripeShards(ctx, st.ID)
	if err != nil {
		return nil, err
	}
	group, stripe := opts.Group, opts.StripeSeq
	resolved, err := location.ResolveArcset(ctx, pool, opts.ArcsetID,
		location.Filter{GroupNo: &group, StripeSeq: &stripe})
	if err != nil {
		return nil, err
	}
	paths := map[int]location.ShardPath{}
	for _, sh := range resolved {
		if sh.GroupNo == group && sh.StripeSeq == stripe {
			paths[sh.Pos] = sh
		}
	}
	posRows := map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.Pos != nil {
			posRows[*row.Pos] = row
		}
	}
	padded := st.PaddedSize

	outputRoot := opts.OutputDir
	if outputRoot == "" {
		outputRoot = a.CurrentPath
	}
	outputRoot, err = filepath.Abs(outputRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve output root: %w", err)
	}

	files := make([]ec.StreamFile, meta.k+meta.m)
	originalSizes := make([]int64, meta.k)
	var targets []int
	var survivors []ec.PositionedFile
	for pos := 0; pos < meta.k+meta.m; pos++ {
		row := posRows[pos]
		if row == nil {
			return nil, fmt.Errorf("stripe group=%d seq=%d has no metadata at pos=%d",
				group, stripe, pos)
		}
		typ := byte('D')
		size := int64(0)
		if pos < meta.k {
			switch row.Type {
			case "DATA":
				typ = 'D'
				size = metaInt64(row.Metadata, "original_size")
				if size == 0 {
					size = row.FileSize
				}
			case "PAD":
				typ = 'P'
			default:
				return nil, fmt.Errorf("stripe group=%d seq=%d pos=%d has type %s, want DATA or PAD",
					group, stripe, pos, row.Type)
			}
		} else {
			if row.Type != "EC" {
				return nil, fmt.Errorf("stripe group=%d seq=%d pos=%d has type %s, want EC",
					group, stripe, pos, row.Type)
			}
			typ = 'E'
			size = row.FileSize
		}
		files[pos] = ec.StreamFile{Type: typ, Size: size}
		if pos < meta.k {
			originalSizes[pos] = size
		}

		sh := paths[pos]
		res := shardverify.Check(sh, true)
		if res.OK {
			path := firstOKPath(res)
			files[pos].Path = path
			survivors = append(survivors, ec.PositionedFile{Pos: pos, File: files[pos]})
			continue
		}
		if pos < meta.k && row.Type == "DATA" {
			if row.Checksum == nil || *row.Checksum == "" {
				return nil, fmt.Errorf("DATA shard %s has no checksum", row.FilePath)
			}
			targets = append(targets, pos)
		}
	}
	if len(targets) == 0 {
		return &StripeResult{
			ArcsetID: opts.ArcsetID, Group: group, StripeSeq: stripe,
			Survivors: survivorList(survivors), Recovered: []shardmeta.ShardRecord{},
			Replicas: []shardmeta.ReplicaRecord{},
		}, nil
	}
	if len(survivors) < meta.k {
		return nil, fmt.Errorf("stripe group=%d seq=%d has %d valid survivors, need %d",
			group, stripe, len(survivors), meta.k)
	}
	// Read the k smallest survivors to minimize recovery I/O.
	sort.SliceStable(survivors, func(i, j int) bool {
		if survivors[i].File.Size != survivors[j].File.Size {
			return survivors[i].File.Size < survivors[j].File.Size
		}
		return survivors[i].Pos < survivors[j].Pos
	})
	survivors = survivors[:meta.k]

	outputs := make([]ec.PositionedFile, 0, len(targets))
	expected := make(map[int]string, len(targets))
	for _, pos := range targets {
		row := posRows[pos]
		path := filepath.Join(outputRoot, row.FilePath)
		outputs = append(outputs, ec.PositionedFile{
			Pos: pos,
			File: ec.StreamFile{
				Path: path, Size: originalSizes[pos], Type: 'D',
			},
		})
		expected[pos] = *row.Checksum
	}
	sums, err := ec.ReconstructStripeStreamingHashedSelected(
		survivors, outputs, meta.k, meta.m, padded, opts.ChunkSize, expected)
	if err != nil {
		return nil, err
	}

	result := &StripeResult{
		ArcsetID: opts.ArcsetID, Group: group, StripeSeq: stripe,
		Survivors: survivorList(survivors),
	}
	sort.Ints(targets)
	for _, pos := range targets {
		row := posRows[pos]
		if row.Partition == nil {
			return nil, fmt.Errorf("DATA shard %s has no partition", row.FilePath)
		}
		path := filepath.Join(outputRoot, row.FilePath)
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		rec := shardmeta.ShardRecord{
			ArcsetID: opts.ArcsetID, Type: "DATA", LogicalPath: row.FilePath,
			GroupNo: group, StripeSeq: stripe, Pos: pos, Partition: *row.Partition,
			FileSize: info.Size(), Checksum: sums[pos], PaddedSize: padded,
			OriginalSize: originalSizes[pos],
		}
		if row.DatasetRef == nil {
			return nil, fmt.Errorf("DATA shard %s has no dataset_ref", row.FilePath)
		}
		ref, err := store.FindDatasetRefByID(ctx, *row.DatasetRef)
		if err != nil {
			return nil, err
		}
		if ref == nil {
			return nil, fmt.Errorf("dataset_ref %d for DATA shard %s not found",
				*row.DatasetRef, row.FilePath)
		}
		rec.DatasetUID = ref.UID
		if row.DatasetKey != nil {
			rec.DatasetKey = *row.DatasetKey
		}
		if row.Seq != nil {
			rec.DatasetSeq = *row.Seq
		}
		result.Recovered = append(result.Recovered, rec)
		result.Replicas = append(result.Replicas, shardmeta.ReplicaRecord{
			ArcsetID: opts.ArcsetID, Partition: rec.Partition,
			StripeSeq: rec.StripeSeq, Pos: rec.Pos, Kind: "global",
			Root: outputRoot, RelPath: rec.LogicalPath, State: "online",
		})
	}
	return result, nil
}

func firstOKPath(res shardverify.Result) string {
	for _, replica := range res.Replicas {
		if replica.Status == shardverify.StatusOK {
			return replica.Path
		}
	}
	return ""
}

func survivorList(survivors []ec.PositionedFile) []Survivor {
	out := make([]Survivor, 0, len(survivors))
	for _, s := range survivors {
		typ := "DATA"
		if s.File.Type == 'E' {
			typ = "EC"
		} else if s.File.Type == 'P' {
			typ = "PAD"
		}
		out = append(out, Survivor{Pos: s.Pos, Type: typ, Path: s.File.Path, Size: s.File.Size})
	}
	return out
}
