// Package validate checks one stripe of arcset DATA shards in PostgreSQL
// placement. It never reads EC shards and never updates global health/status.
package validate

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardverify"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options selects one stripe.
type Options struct {
	ArcsetID  int64
	Group     int
	StripeSeq int
}

// Failure is one failed DATA position.
type Failure struct {
	Pos         int    `json:"pos"`
	LogicalPath string `json:"logical_path,omitempty"`
	Type        string `json:"type,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

// Report is the result for one stripe.
type Report struct {
	ArcsetID   int64     `json:"arcset_id"`
	Group      int       `json:"group"`
	StripeSeq  int       `json:"stripe_seq"`
	DataShards int       `json:"data_shards"`
	Failed     int       `json:"failed"`
	Failures   []Failure `json:"failures"`
}

// Summary is the result of validating every stripe in an arcset.
type Summary struct {
	ArcsetID      int64 `json:"arcset_id"`
	Stripes       int   `json:"stripes"`
	FailedStripes int   `json:"failed_stripes"`
	FailedShards  int   `json:"failed_shards"`
}

type checker struct {
	arcsetID int64
	meta     stripeMeta
	rows     []*arcset.ShardRow
	resolved []location.ShardPath
}

// Run validates one stripe and returns failures without writing metadata.
func Run(ctx context.Context, pool *pgxpool.Pool, opts Options) (*Report, error) {
	if opts.ArcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	if opts.Group < 0 || opts.StripeSeq < 0 {
		return nil, fmt.Errorf("group and stripe-seq must be non-negative")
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
	st, err := store.FindStripe(ctx, opts.ArcsetID, opts.Group, opts.StripeSeq)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("stripe group=%d seq=%d not found", opts.Group, opts.StripeSeq)
	}
	rows, err := store.ListStripeShards(ctx, st.ID)
	if err != nil {
		return nil, fmt.Errorf("list stripe shards: %w", err)
	}
	group, stripe := opts.Group, opts.StripeSeq
	resolved, err := location.ResolveArcset(ctx, pool, opts.ArcsetID,
		location.Filter{GroupNo: &group, StripeSeq: &stripe})
	if err != nil {
		return nil, err
	}
	c := &checker{arcsetID: opts.ArcsetID, meta: meta, rows: rows, resolved: resolved}
	report := c.check(opts.Group, opts.StripeSeq)
	return &report, nil
}

// RunArcset validates every stripe that has placement rows. The CLI exposes
// only the single-stripe form; this helper is for external orchestration such
// as the WebUI pipeline.
func RunArcset(ctx context.Context, pool *pgxpool.Pool, arcsetID int64) (*Summary, error) {
	if arcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	meta, err := parseMeta(a.Metadata)
	if err != nil {
		return nil, err
	}
	rows, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list shards: %w", err)
	}
	resolved, err := location.ResolveArcset(ctx, pool, arcsetID, location.Filter{})
	if err != nil {
		return nil, err
	}
	c := &checker{arcsetID: arcsetID, meta: meta, rows: rows, resolved: resolved}
	keys := stripeKeys(rows)
	summary := &Summary{ArcsetID: arcsetID, Stripes: len(keys)}
	for _, key := range keys {
		report := c.check(key.group, key.stripe)
		if report.Failed > 0 {
			summary.FailedStripes++
			summary.FailedShards += report.Failed
		}
	}
	return summary, nil
}

type stripeKey struct {
	group  int
	stripe int
}

func stripeKeys(rows []*arcset.ShardRow) []stripeKey {
	seen := map[stripeKey]bool{}
	var keys []stripeKey
	for _, row := range rows {
		if row.GroupNo == nil || row.StripeSeq == nil {
			continue
		}
		key := stripeKey{*row.GroupNo, *row.StripeSeq}
		if seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].group != keys[j].group {
			return keys[i].group < keys[j].group
		}
		return keys[i].stripe < keys[j].stripe
	})
	return keys
}

func (c *checker) check(group, stripe int) Report {
	report := Report{
		ArcsetID: c.arcsetID, Group: group, StripeSeq: stripe,
		DataShards: c.meta.k, Failures: []Failure{},
	}
	rows := map[int]*arcset.ShardRow{}
	for _, row := range c.rows {
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			continue
		}
		if *row.GroupNo == group && *row.StripeSeq == stripe {
			rows[*row.Pos] = row
		}
	}
	shards := map[int]location.ShardPath{}
	for _, sh := range c.resolved {
		if sh.GroupNo == group && sh.StripeSeq == stripe {
			shards[sh.Pos] = sh
		}
	}
	for pos := 0; pos < c.meta.k; pos++ {
		row := rows[pos]
		if row == nil {
			// Open stripes and the last m=0 stripe may have no shard at a
			// position yet; validate only existing DATA/PAD shards.
			continue
		}
		if row.Type != "DATA" && row.Type != "PAD" {
			report.Failures = append(report.Failures, Failure{
				Pos: pos, LogicalPath: row.FilePath, Type: row.Type,
				Status: "invalid_type",
				Detail: fmt.Sprintf("position %d is %s, want DATA or PAD", pos, row.Type),
			})
			continue
		}
		sh, ok := shards[pos]
		if !ok {
			report.Failures = append(report.Failures, Failure{
				Pos: pos, LogicalPath: row.FilePath, Type: row.Type,
				Status: shardverify.StatusNoReplica,
			})
			continue
		}
		res := shardverify.Check(sh, row.Type == "DATA")
		if res.OK {
			continue
		}
		report.Failures = append(report.Failures, Failure{
			Pos: pos, LogicalPath: row.FilePath, Type: row.Type,
			Status: res.Status, Detail: firstFailureDetail(res),
		})
	}
	report.Failed = len(report.Failures)
	return report
}

func firstFailureDetail(res shardverify.Result) string {
	for _, replica := range res.Failures() {
		detail := replica.Status
		if replica.Detail != "" {
			detail += ": " + replica.Detail
		}
		return detail
	}
	return ""
}

type stripeMeta struct {
	k, m int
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
	if k <= 0 || mcount < 0 {
		return stripeMeta{}, fmt.Errorf("invalid ec parameters %d+%d", k, mcount)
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
