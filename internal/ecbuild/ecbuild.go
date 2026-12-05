// Package ecbuild generates EC/PAD files without writing metadata.
package ecbuild

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options selects stripes to encode.
type Options struct {
	ArcsetID  int64
	Group     *int
	Stripe    *int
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

type stripeKey struct{ group, stripe int }

type posKey struct {
	stripe stripeKey
	pos    int
}

// Pad writes zero-byte PAD files for incomplete stripes.
func Pad(ctx context.Context, pool *pgxpool.Pool, opts Options) (*Result, error) {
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
		return &Result{}, nil
	}
	rows, err := store.ListShards(ctx, opts.ArcsetID)
	if err != nil {
		return nil, err
	}
	outputRoot, err := outputRoot(opts, a)
	if err != nil {
		return nil, err
	}

	stripes := groupAll(rows, m.k)
	var out Result
	for key, positions := range stripes {
		if opts.Group != nil && key.group != *opts.Group {
			continue
		}
		if opts.Stripe != nil && key.stripe != *opts.Stripe {
			continue
		}
		if len(positions) >= m.k {
			continue
		}
		for pos := 0; pos < m.k; pos++ {
			if _, ok := positions[pos]; ok {
				continue
			}
			part := partition(m.layout, key.group, pos, key.stripe, m.k, m.m)
			logical := filepath.Join(fmt.Sprintf("%0*d", m.partitionWidth, part),
				fmt.Sprintf("%0*dP%s", m.seqWidth, key.stripe, shardExt(m.format, m.compress)))
			path := filepath.Join(outputRoot, logical)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, nil, 0644); err != nil {
				return nil, fmt.Errorf("create PAD %s: %w", path, err)
			}
			out.Shards = append(out.Shards, shardmeta.ShardRecord{
				ArcsetID: opts.ArcsetID, GroupNo: key.group, StripeSeq: key.stripe,
				Partition: part, Pos: pos, Type: "PAD", LogicalPath: logical,
				FileSize: 0, PaddedSize: 0, OriginalSize: 0,
			})
			out.Replicas = append(out.Replicas, shardmeta.ReplicaRecord{
				ArcsetID: opts.ArcsetID, Partition: part, StripeSeq: key.stripe, Pos: pos,
				Kind: "global", Root: outputRoot, RelPath: logical, State: "online",
			})
		}
	}
	return &out, nil
}

// EC encodes all complete stripes; missing positions must have PAD rows.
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
	a, err := store.FindByID(ctx, opts.ArcsetID)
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
	rows, err := store.ListShards(ctx, opts.ArcsetID)
	if err != nil {
		return nil, err
	}
	outputRoot, err := outputRoot(opts, a)
	if err != nil {
		return nil, err
	}
	resolved, err := location.ResolveArcset(ctx, pool, opts.ArcsetID, location.Filter{})
	if err != nil {
		return nil, err
	}
	paths := map[posKey]location.ShardPath{}
	for _, sh := range resolved {
		key := posKey{stripe: stripeKey{sh.GroupNo, sh.StripeSeq}, pos: sh.Pos}
		paths[key] = sh
	}

	stripes := groupAll(rows, m.k)
	keys := make([]stripeKey, 0, len(stripes))
	for key, positions := range stripes {
		if opts.Group != nil && key.group != *opts.Group {
			continue
		}
		if opts.Stripe != nil && key.stripe != *opts.Stripe {
			continue
		}
		if len(positions) < m.k {
			return nil, fmt.Errorf("stripe group=%d seq=%d is incomplete; run shard pad first",
				key.group, key.stripe)
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("no matching full stripes")
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].group != keys[j].group {
			return keys[i].group < keys[j].group
		}
		return keys[i].stripe < keys[j].stripe
	})

	var out Result
	for _, key := range keys {
		positions := stripes[key]
		dataPaths := make([]string, m.k)
		dataSizes := make([]int64, m.k)
		padPaths := make([]string, m.k)
		for pos := 0; pos < m.k; pos++ {
			row := positions[pos]
			if row == nil {
				return nil, fmt.Errorf("stripe group=%d seq=%d missing pos %d", key.group, key.stripe, pos)
			}
			shPath, ok := paths[posKey{stripe: key, pos: pos}]
			if !ok {
				return nil, fmt.Errorf("stripe group=%d seq=%d pos %d has no metadata", key.group, key.stripe, pos)
			}
			switch row.Type {
			case "DATA":
				path, err := firstAvailable(shPath)
				if err != nil {
					return nil, err
				}
				dataPaths[pos] = path
				dataSizes[pos] = row.FileSize
			case "PAD":
				part := partition(m.layout, key.group, pos, key.stripe, m.k, m.m)
				logical := filepath.Join(fmt.Sprintf("%0*d", m.partitionWidth, part),
					fmt.Sprintf("%0*dP%s", m.seqWidth, key.stripe, shardExt(m.format, m.compress)))
				path := filepath.Join(outputRoot, logical)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					return nil, err
				}
				if err := os.WriteFile(path, nil, 0644); err != nil {
					return nil, fmt.Errorf("create PAD %s: %w", path, err)
				}
				padPaths[pos] = path
			}
		}

		ecPaths := make([]string, m.m)
		partitions := make([]int, m.m)
		for i := 0; i < m.m; i++ {
			pos := m.k + i
			partitions[i] = partition(m.layout, key.group, pos, key.stripe, m.k, m.m)
			logical := filepath.Join(fmt.Sprintf("%0*d", m.partitionWidth, partitions[i]),
				fmt.Sprintf("%0*dE%s", m.seqWidth, key.stripe, shardExt(m.format, m.compress)))
			ecPaths[i] = filepath.Join(outputRoot, logical)
			if err := os.MkdirAll(filepath.Dir(ecPaths[i]), 0755); err != nil {
				return nil, err
			}
			out.Shards = append(out.Shards, shardmeta.ShardRecord{
				ArcsetID: opts.ArcsetID, GroupNo: key.group, StripeSeq: key.stripe,
				Partition: partitions[i], Pos: pos, Type: "EC", LogicalPath: logical,
				PaddedSize: 0, OriginalSize: 0,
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
			for j := range out.Shards {
				if out.Shards[j].ArcsetID == opts.ArcsetID && out.Shards[j].GroupNo == key.group &&
					out.Shards[j].StripeSeq == key.stripe && out.Shards[j].Pos == m.k+i {
					out.Shards[j].FileSize = info.Size()
					out.Shards[j].PaddedSize = padded
					if i < len(ecSums) {
						out.Shards[j].SHA256 = ecSums[i]
					}
				}
			}
		}
		for pos, p := range padPaths {
			if p == "" {
				continue
			}
			part := partition(m.layout, key.group, pos, key.stripe, m.k, m.m)
			logical, _ := filepath.Rel(outputRoot, p)
			out.Shards = append(out.Shards, shardmeta.ShardRecord{
				ArcsetID: opts.ArcsetID, GroupNo: key.group, StripeSeq: key.stripe,
				Partition: part, Pos: pos, Type: "PAD", LogicalPath: logical,
				FileSize: 0, PaddedSize: padded,
			})
		}
		for _, s := range out.Shards {
			if s.GroupNo != key.group || s.StripeSeq != key.stripe {
				continue
			}
			out.Replicas = append(out.Replicas, shardmeta.ReplicaRecord{
				ArcsetID: opts.ArcsetID, Partition: s.Partition, StripeSeq: s.StripeSeq,
				Pos: s.Pos, Kind: "global", Root: outputRoot, RelPath: s.LogicalPath,
				State: "online",
			})
		}
	}
	return &out, nil
}

func groupAll(rows []*arcset.ShardRow, k int) map[stripeKey]map[int]*arcset.ShardRow {
	out := map[stripeKey]map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			continue
		}
		if *row.Pos >= k || (row.Type != "DATA" && row.Type != "PAD") {
			continue
		}
		key := stripeKey{*row.GroupNo, *row.StripeSeq}
		if out[key] == nil {
			out[key] = map[int]*arcset.ShardRow{}
		}
		out[key][*row.Pos] = row
	}
	return out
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
