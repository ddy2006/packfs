// Package ecbuild generates EC/PAD files without writing metadata.
package ecbuild

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options selects one stripe.
type Options struct {
	ArcsetID  int64
	Group     int
	Stripe    int
	ChunkSize int
	OutputDir string
	IOMode    string
}

// Result is the data-plane output for EC/PAD generation.
type Result struct {
	Shards   []shardmeta.ShardRecord
	Replicas []shardmeta.ReplicaRecord
}

type meta struct {
	k, m           int
	groupCount     int
	partitionWidth int
	seqWidth       int
	layout         string
	format         string
	compress       string
}

// Pad writes zero-byte PAD files for the missing DATA positions of one stripe.
func Pad(ctx context.Context, pool *pgxpool.Pool, opts Options) (*Result, error) {
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, opts.ArcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	m, err := parseMeta(a.Metadata)
	if err != nil {
		return nil, err
	}
	if m.m == 0 {
		return &Result{}, nil
	}
	st, err := store.FindStripe(ctx, opts.ArcsetID, opts.Group, opts.Stripe)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("stripe group=%d seq=%d not found; run arcset import-data-shard for the DATA shards first",
			opts.Group, opts.Stripe)
	}
	if st.DataCount+st.PadCount >= m.k {
		return &Result{}, nil
	}
	rows, err := store.ListStripeShards(ctx, st.ID)
	if err != nil {
		return nil, err
	}
	positions := map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.Pos != nil {
			positions[*row.Pos] = row
		}
	}
	outputRoot, err := outputRoot(opts, a)
	if err != nil {
		return nil, err
	}

	var out Result
	for pos := 0; pos < m.k; pos++ {
		if positions[pos] != nil {
			continue
		}
		part := partition(m.layout, opts.Group, pos, opts.Stripe, m.k, m.m)
		logical := filepath.Join(fmt.Sprintf("%0*d", m.partitionWidth, part),
			fmt.Sprintf("%0*dP%s", m.seqWidth, opts.Stripe, shardExt(m.format, m.compress)))
		path := filepath.Join(outputRoot, logical)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(path, nil, 0644); err != nil {
			return nil, fmt.Errorf("create PAD %s: %w", path, err)
		}
		out.Shards = append(out.Shards, shardmeta.ShardRecord{
			ArcsetID: opts.ArcsetID, GroupNo: opts.Group, StripeSeq: opts.Stripe,
			Partition: part, Pos: pos, Type: "PAD", LogicalPath: logical,
			FileSize: 0, PaddedSize: 0, OriginalSize: 0,
		})
		out.Replicas = append(out.Replicas, shardmeta.ReplicaRecord{
			ArcsetID: opts.ArcsetID, Partition: part, StripeSeq: opts.Stripe, Pos: pos,
			Kind: "global", Root: outputRoot, RelPath: logical, State: "online",
		})
	}
	return &out, nil
}

// EC encodes all m parity shards for one full stripe. It never creates PAD
// files; missing PAD rows or files are errors.
func EC(ctx context.Context, pool *pgxpool.Pool, opts Options) (*Result, error) {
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
	a, err := store.FindByIDBasic(ctx, opts.ArcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	m, err := parseMeta(a.Metadata)
	if err != nil {
		return nil, err
	}
	if m.m == 0 {
		return &Result{}, nil
	}
	st, err := store.FindStripe(ctx, opts.ArcsetID, opts.Group, opts.Stripe)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("stripe group=%d seq=%d not found; run arcset import-data-shard for the DATA shards first",
			opts.Group, opts.Stripe)
	}
	if !st.Full(m.k) {
		return nil, fmt.Errorf("stripe group=%d seq=%d has %d DATA/PAD positions, want %d; run stripe pad first",
			opts.Group, opts.Stripe, st.DataCount+st.PadCount, m.k)
	}
	rows, err := store.ListStripeShards(ctx, st.ID)
	if err != nil {
		return nil, err
	}
	positions := map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.Pos != nil {
			positions[*row.Pos] = row
		}
	}
	outputRoot, err := outputRoot(opts, a)
	if err != nil {
		return nil, err
	}
	group, stripe := opts.Group, opts.Stripe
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

	dataPaths := make([]string, m.k)
	dataSizes := make([]int64, m.k)
	for pos := 0; pos < m.k; pos++ {
		row := positions[pos]
		if row == nil {
			return nil, fmt.Errorf("stripe group=%d seq=%d missing pos %d; run stripe pad first",
				group, stripe, pos)
		}
		sh, ok := paths[pos]
		if !ok {
			return nil, fmt.Errorf("stripe group=%d seq=%d pos %d has no metadata", group, stripe, pos)
		}
		switch row.Type {
		case "DATA":
			path, err := firstAvailable(sh)
			if err != nil {
				return nil, err
			}
			dataPaths[pos] = path
			dataSizes[pos] = row.FileSize
		case "PAD":
			path, err := firstAvailable(sh)
			if err != nil {
				return nil, fmt.Errorf("PAD file at pos %d is unavailable; run stripe pad first: %w", pos, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				return nil, fmt.Errorf("stat PAD %s: %w", path, err)
			}
			if info.Size() != 0 {
				return nil, fmt.Errorf("PAD %s has size %d, want 0", path, info.Size())
			}
			dataPaths[pos] = path
			dataSizes[pos] = 0
		default:
			return nil, fmt.Errorf("stripe group=%d seq=%d pos %d has type %s, want DATA or PAD",
				group, stripe, pos, row.Type)
		}
	}

	out := &Result{}
	ecPaths := make([]string, m.m)
	for i := 0; i < m.m; i++ {
		pos := m.k + i
		part := partition(m.layout, group, pos, stripe, m.k, m.m)
		logical := filepath.Join(fmt.Sprintf("%0*d", m.partitionWidth, part),
			fmt.Sprintf("%0*dE%s", m.seqWidth, stripe, shardExt(m.format, m.compress)))
		ecPaths[i] = filepath.Join(outputRoot, logical)
		if err := os.MkdirAll(filepath.Dir(ecPaths[i]), 0755); err != nil {
			return nil, err
		}
		out.Shards = append(out.Shards, shardmeta.ShardRecord{
			ArcsetID: opts.ArcsetID, GroupNo: group, StripeSeq: stripe,
			Partition: part, Pos: pos, Type: "EC", LogicalPath: logical,
		})
	}

	var padded int64
	var ecSums []string
	if ioMode.IsLegacy() {
		padded, err = ec.EncodeStripeStreaming(dataPaths, dataSizes, ecPaths, m.k, m.m, opts.ChunkSize)
	} else {
		padded, ecSums, err = ec.EncodeStripeStreamingHashed(dataPaths, dataSizes, ecPaths, m.k, m.m, opts.ChunkSize)
	}
	if err != nil {
		return nil, err
	}
	for i := range ecPaths {
		info, err := os.Stat(ecPaths[i])
		if err != nil {
			return nil, err
		}
		out.Shards[i].FileSize = info.Size()
		out.Shards[i].PaddedSize = padded
		if i < len(ecSums) {
			out.Shards[i].SHA256 = ecSums[i]
		}
		out.Replicas = append(out.Replicas, shardmeta.ReplicaRecord{
			ArcsetID: opts.ArcsetID, Partition: out.Shards[i].Partition,
			StripeSeq: stripe, Pos: out.Shards[i].Pos, Kind: "global",
			Root: outputRoot, RelPath: out.Shards[i].LogicalPath, State: "online",
		})
	}
	return out, nil
}

func firstAvailable(sh location.ShardPath) (string, error) {
	for _, r := range sh.Replicas {
		if r.Available {
			return r.Path, nil
		}
	}
	return "", fmt.Errorf("NEED_STAGE: shard %s has no available replica", sh.LogicalPath)
}

func outputRoot(opts Options, a *arcset.Arcset) (string, error) {
	root := opts.OutputDir
	if root == "" {
		root = a.CurrentPath
	}
	if root == "" {
		return "", fmt.Errorf("arcset has no target root")
	}
	return filepath.Abs(root)
}

func parseMeta(m map[string]any) (meta, error) {
	ecStr := metaString(m, "ec")
	parts := strings.SplitN(ecStr, "+", 2)
	if len(parts) != 2 {
		return meta{}, fmt.Errorf("invalid ec metadata %q", ecStr)
	}
	k, err := strconv.Atoi(parts[0])
	if err != nil {
		return meta{}, fmt.Errorf("invalid ec metadata %q", ecStr)
	}
	mcount, err := strconv.Atoi(parts[1])
	if err != nil {
		return meta{}, fmt.Errorf("invalid ec metadata %q", ecStr)
	}
	out := meta{
		k: k, m: mcount,
		groupCount:     metaInt(m, "group_count"),
		partitionWidth: metaInt(m, "partition_width"),
		seqWidth:       metaInt(m, "seq_width"),
		layout:         metaString(m, "layout"),
		format:         metaString(m, "format"),
		compress:       metaString(m, "compress"),
	}
	if out.groupCount <= 0 {
		out.groupCount = 1
	}
	if out.partitionWidth == 0 {
		out.partitionWidth = 2
	}
	if out.seqWidth == 0 {
		out.seqWidth = 3
	}
	if out.layout == "" {
		out.layout = "raid3"
	}
	if out.format == "" {
		out.format = "bin"
	}
	if out.k <= 0 {
		return meta{}, fmt.Errorf("invalid k in ec metadata")
	}
	return out, nil
}

func partition(layout string, group, pos, stripe, k, m int) int {
	if layout == "raid5" {
		return group*(k+m) + ((pos + stripe) % (k + m))
	}
	return group*(k+m) + pos
}

func shardExt(format, compress string) string {
	if format == "" {
		format = "bin"
	}
	algo := ""
	switch compress {
	case "zstd", "zstd_seekable", "segment:zstd":
		algo = "zst"
	case "xz", "segment:xz":
		algo = "xz"
	}
	switch compress {
	case "zstd", "xz", "zstd_seekable":
		return "." + format + "." + algo
	case "segment:zstd", "segment:xz":
		return "." + algo + "." + format
	default:
		return "." + format
	}
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int64:
		return int(v)
	case int:
		return v
	}
	return 0
}
