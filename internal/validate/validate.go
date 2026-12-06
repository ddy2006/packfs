// Package validate checks arcset DATA and EC shards in PostgreSQL placement.
package validate

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options controls validation.
type Options struct {
	ArcsetID  int64
	Stage     string // data | ec | all
	ChunkSize int
}

// Run validates an arcset and updates health/status on success.
func Run(ctx context.Context, pool *pgxpool.Pool, opts Options) error {
	if opts.Stage == "" {
		opts.Stage = "all"
	}
	if opts.Stage != "data" && opts.Stage != "ec" && opts.Stage != "all" {
		return fmt.Errorf("stage must be data, ec, or all")
	}
	if opts.ChunkSize == 0 {
		opts.ChunkSize = ec.DefaultChunkSize
	}
	if err := ec.ValidateChunkSize(opts.ChunkSize); err != nil {
		return err
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByID(ctx, opts.ArcsetID)
	if err != nil {
		return fmt.Errorf("find arcset: %w", err)
	}
	meta, err := parseMeta(a.Metadata)
	if err != nil {
		return err
	}
	if opts.Stage == "ec" && meta.m == 0 {
		return fmt.Errorf("arcset has no EC (m=0)")
	}
	rows, err := store.ListShards(ctx, opts.ArcsetID)
	if err != nil {
		return err
	}
	relations, err := store.ListRelations(ctx, opts.ArcsetID)
	if err != nil {
		return err
	}

	paths, err := loadPaths(ctx, pool, opts.ArcsetID)
	if err != nil {
		return err
	}
	if opts.Stage == "data" || opts.Stage == "all" {
		checkDataSHA := opts.Stage == "data" || (opts.Stage == "all" && meta.m == 0)
		if err := validateData(rows, paths, checkDataSHA); err != nil {
			return err
		}
		if opts.Stage == "data" {
			return store.SetHealth(ctx, opts.ArcsetID, "ok")
		}
	}
	if opts.Stage == "all" {
		if err := validateShardCounts(rows, relations); err != nil {
			return err
		}
	}
	if meta.m > 0 && (opts.Stage == "ec" || opts.Stage == "all") {
		if err := validateEC(meta, rows, paths, opts.Stage == "all", opts.ChunkSize); err != nil {
			return err
		}
	}
	if opts.Stage == "all" {
		return store.CompleteBuild(ctx, opts.ArcsetID)
	}
	if err := store.SetParityDegraded(ctx, opts.ArcsetID, false); err != nil {
		return err
	}
	return store.SetHealth(ctx, opts.ArcsetID, "ok")
}

func validateData(rows []*arcset.ShardRow, paths map[string]string, checksum bool) error {
	for _, row := range rows {
		if row.Type != "DATA" {
			continue
		}
		path := paths[dataKey(row)]
		if path == "" {
			return fmt.Errorf("NEED_STAGE: DATA shard %s has no available replica", row.FilePath)
		}
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("DATA shard %s: %w", row.FilePath, err)
		}
		if row.FileSize > 0 && info.Size() != row.FileSize {
			return fmt.Errorf("DATA shard %s size mismatch: db=%d disk=%d",
				row.FilePath, row.FileSize, info.Size())
		}
		// stage=all 时，带 stripe placement 的 DATA 在 validateEC 的同一次
		// 读取中计算 SHA；这里只补算没有 placement、无法进入 stripe 的 DATA。
		hasPlacement := row.GroupNo != nil && row.StripeSeq != nil && row.Pos != nil
		if (checksum || !hasPlacement) && row.SHA256 != nil && *row.SHA256 != "" {
			sum, err := ec.SHA256File(path)
			if err != nil {
				return err
			}
			if sum != *row.SHA256 {
				return fmt.Errorf("DATA shard %s checksum mismatch", row.FilePath)
			}
		}
	}
	return nil
}

func validateShardCounts(rows []*arcset.ShardRow, relations []arcset.RelationDatasetRow) error {
	counts := map[int64]int{}
	for _, row := range rows {
		if row.Type == "DATA" && row.DatasetRef != nil {
			counts[*row.DatasetRef]++
		}
	}
	for _, rel := range relations {
		expected := metaInt64(rel.Metadata, "shard_count")
		if expected > 0 && int64(counts[rel.DatasetRef]) < expected {
			return fmt.Errorf("dataset %s shard_count incomplete: expected=%d actual=%d",
				rel.UID, expected, counts[rel.DatasetRef])
		}
	}
	return nil
}

type stripeKey struct {
	group  int
	stripe int
}

func validateEC(meta stripeMeta, rows []*arcset.ShardRow, paths map[string]string,
	verifyData bool, chunkSize int) error {
	stripes := map[stripeKey]map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			continue
		}
		key := stripeKey{*row.GroupNo, *row.StripeSeq}
		if stripes[key] == nil {
			stripes[key] = map[int]*arcset.ShardRow{}
		}
		stripes[key][*row.Pos] = row
	}
	for key, positions := range stripes {
		padded := int64(0)
		for _, row := range positions {
			if n := metaInt64(row.Metadata, "padded_size"); n > padded {
				padded = n
			}
			if row.Type == "EC" && row.FileSize > padded {
				padded = row.FileSize
			}
		}
		if padded <= 0 {
			return fmt.Errorf("stripe group=%d seq=%d has no padded_size", key.group, key.stripe)
		}
		files := make([]ec.StreamFile, meta.k+meta.m)
		for pos := 0; pos < meta.k+meta.m; pos++ {
			row := positions[pos]
			if row == nil {
				return fmt.Errorf("stripe group=%d seq=%d missing pos=%d", key.group, key.stripe, pos)
			}
			typ := byte('D')
			if pos >= meta.k {
				typ = 'E'
			} else if row.Type == "PAD" {
				typ = 'P'
			}
			path := paths[placementKey(key.group, key.stripe, pos)]
			if path == "" {
				return fmt.Errorf("NEED_STAGE: shard %s at group=%d seq=%d pos=%d has no available replica",
					row.FilePath, key.group, key.stripe, pos)
			}
			files[pos] = ec.StreamFile{Path: path, Size: row.FileSize, Type: typ}
		}
		if verifyData {
			expected := map[int]string{}
			for pos, row := range positions {
				if pos < meta.k && row.Type == "DATA" && row.SHA256 != nil && *row.SHA256 != "" {
					expected[pos] = *row.SHA256
				}
			}
			sums, ok, err := ec.VerifyStripeStreamingHashed(files, meta.k, meta.m,
				padded, chunkSize)
			if err != nil {
				return err
			}
			for pos, want := range expected {
				if sums[pos] != want {
					return fmt.Errorf("DATA shard %s checksum mismatch", positions[pos].FilePath)
				}
			}
			if !ok {
				return fmt.Errorf("stripe group=%d seq=%d verification failed", key.group, key.stripe)
			}
			continue
		}
		ok, err := ec.VerifyStripeStreaming(files, meta.k, meta.m, padded, chunkSize)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("stripe group=%d seq=%d verification failed", key.group, key.stripe)
		}
	}
	return nil
}

type stripeMeta struct {
	k, m int
}

func loadPaths(ctx context.Context, pool *pgxpool.Pool, arcsetID int64) (map[string]string, error) {
	resolved, err := location.ResolveArcset(ctx, pool, arcsetID, location.Filter{})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, sh := range resolved {
		path := firstAvailable(sh)
		if path == "" {
			continue
		}
		if sh.Type == "DATA" {
			out[fmt.Sprintf("d:%d/%d", sh.DatasetRef, sh.DatasetSeq)] = path
		}
		out[placementKey(sh.GroupNo, sh.StripeSeq, sh.Pos)] = path
	}
	return out, nil
}

func dataKey(row *arcset.ShardRow) string {
	var ref int64
	var seq int
	if row.DatasetRef != nil {
		ref = *row.DatasetRef
	}
	if row.Seq != nil {
		seq = *row.Seq
	}
	return fmt.Sprintf("d:%d/%d", ref, seq)
}

func placementKey(group, stripe, pos int) string {
	return fmt.Sprintf("p:%d/%d/%d", group, stripe, pos)
}

func firstAvailable(sh location.ShardPath) string {
	for _, r := range sh.Replicas {
		if r.Available {
			return r.Path
		}
	}
	return ""
}

func parseMeta(m map[string]any) (stripeMeta, error) {
	parts := strings.SplitN(metaString(m, "ec"), "+", 2)
	if len(parts) != 2 {
		return stripeMeta{}, fmt.Errorf("invalid ec metadata")
	}
	k, err := strconv.Atoi(parts[0])
	if err != nil {
		return stripeMeta{}, fmt.Errorf("invalid ec k")
	}
	mcount, err := strconv.Atoi(parts[1])
	if err != nil {
		return stripeMeta{}, fmt.Errorf("invalid ec m")
	}
	return stripeMeta{k: k, m: mcount}, nil
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}
