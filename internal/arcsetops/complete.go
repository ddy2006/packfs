package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CompleteResult summarizes a completed arcset layout.
type CompleteResult struct {
	ArcsetID int64  `json:"arcset_id"`
	Status   string `json:"status"`
	Stripes  int    `json:"stripes"`
	Shards   int    `json:"shards"`
}

type completeStripeKey struct {
	group  int
	stripe int
}

// Complete checks arcset placement metadata and marks the arcset completed.
// It does not read shard files and does not change health or parity state.
func Complete(ctx context.Context, pool *pgxpool.Pool, arcsetID int64) (*CompleteResult, error) {
	if arcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByID(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	rows, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list shards: %w", err)
	}
	stripeRows, err := store.ListStripes(ctx, arcsetID, nil)
	if err != nil {
		return nil, fmt.Errorf("list stripes: %w", err)
	}
	result := &CompleteResult{
		ArcsetID: arcsetID, Status: "completed",
		Stripes: len(stripeRows), Shards: len(rows),
	}
	if a.Status == "completed" {
		if _, err := store.DeleteArcsetReplicas(ctx, arcsetID); err != nil {
			return nil, fmt.Errorf("cleanup arcset replicas: %w", err)
		}
		return result, nil
	}
	if a.Status != "building" {
		return nil, fmt.Errorf("arcset must be building to complete, got %s", a.Status)
	}
	ecStr, _ := a.Metadata["ec"].(string)
	cfg, err := ec.ParseConfig(ecStr)
	if err != nil {
		return nil, fmt.Errorf("parse ec metadata: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid ec metadata: %w", err)
	}
	if len(stripeRows) == 0 {
		return nil, fmt.Errorf("arcset has no stripes")
	}
	stripeState := make(map[completeStripeKey]*arcset.StripeRow, len(stripeRows))
	for _, st := range stripeRows {
		stripeState[completeStripeKey{st.GroupNo, st.StripeSeq}] = st
	}
	relations, err := store.ListRelations(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list relations: %w", err)
	}
	if len(relations) == 0 {
		return nil, fmt.Errorf("arcset has no dataset")
	}
	expected := make(map[int64]int64, len(relations))
	for _, rel := range relations {
		n := metaInt64(rel.Metadata, "shard_count")
		if n <= 0 {
			return nil, fmt.Errorf("dataset %s has no shard_count", rel.UID)
		}
		expected[rel.DatasetRef] = n
	}

	dataCounts := map[int64]int64{}
	stripes := map[completeStripeKey]map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.FilePath == "" {
			return nil, fmt.Errorf("shard id=%d has empty logical_path", row.ID)
		}
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			return nil, fmt.Errorf("shard %s has no group/stripe/pos", row.FilePath)
		}
		if row.Partition == nil {
			return nil, fmt.Errorf("shard %s has no partition", row.FilePath)
		}
		pos := *row.Pos
		if pos < 0 || pos >= cfg.K+cfg.M {
			return nil, fmt.Errorf("shard %s has invalid pos=%d", row.FilePath, pos)
		}
		key := completeStripeKey{*row.GroupNo, *row.StripeSeq}
		if stripeState[key] == nil {
			return nil, fmt.Errorf("shard %s references unknown stripe group=%d seq=%d",
				row.FilePath, key.group, key.stripe)
		}
		if stripes[key] == nil {
			stripes[key] = map[int]*arcset.ShardRow{}
		}
		if stripes[key][pos] != nil {
			return nil, fmt.Errorf("stripe group=%d seq=%d has duplicate pos=%d",
				key.group, key.stripe, pos)
		}
		stripes[key][pos] = row

		switch row.Type {
		case "DATA":
			if pos >= cfg.K {
				return nil, fmt.Errorf("DATA shard %s is at EC pos=%d", row.FilePath, pos)
			}
			if row.DatasetRef == nil || row.Seq == nil {
				return nil, fmt.Errorf("DATA shard %s has no dataset_ref/seq", row.FilePath)
			}
			if row.Checksum == nil || *row.Checksum == "" {
				return nil, fmt.Errorf("DATA shard %s has no checksum", row.FilePath)
			}
			dataCounts[*row.DatasetRef]++
		case "EC":
			if cfg.M == 0 {
				return nil, fmt.Errorf("EC shard %s requires m>0", row.FilePath)
			}
			if pos < cfg.K {
				return nil, fmt.Errorf("EC shard %s is at DATA pos=%d", row.FilePath, pos)
			}
			if row.Checksum == nil || *row.Checksum == "" {
				return nil, fmt.Errorf("EC shard %s has no checksum", row.FilePath)
			}
		case "PAD":
			if cfg.M == 0 {
				return nil, fmt.Errorf("PAD shard %s requires m>0", row.FilePath)
			}
			if pos >= cfg.K {
				return nil, fmt.Errorf("PAD shard %s is at EC pos=%d", row.FilePath, pos)
			}
			if row.FileSize != 0 {
				return nil, fmt.Errorf("PAD shard %s has file_size=%d, want 0",
					row.FilePath, row.FileSize)
			}
		default:
			return nil, fmt.Errorf("shard %s has unsupported type %s", row.FilePath, row.Type)
		}
	}
	if len(stripes) == 0 {
		return nil, fmt.Errorf("arcset has no stripes")
	}
	for ref, want := range expected {
		if got := dataCounts[ref]; got != want {
			return nil, fmt.Errorf("dataset_ref %d has %d DATA shards, want %d",
				ref, got, want)
		}
	}
	for ref := range dataCounts {
		if _, ok := expected[ref]; !ok {
			return nil, fmt.Errorf("DATA shards reference unknown dataset_ref %d", ref)
		}
	}
	for key, st := range stripeState {
		positions := stripes[key]
		if cfg.M == 0 {
			if st.ECState != "none" {
				return nil, fmt.Errorf("stripe group=%d seq=%d has ec_state=%s, want none",
					key.group, key.stripe, st.ECState)
			}
			if len(positions) == 0 {
				return nil, fmt.Errorf("stripe group=%d seq=%d has no shards",
					key.group, key.stripe)
			}
			continue
		}
		if !st.Full(cfg.K) {
			return nil, fmt.Errorf("stripe group=%d seq=%d has %d DATA/PAD positions, want %d",
				key.group, key.stripe, st.DataCount+st.PadCount, cfg.K)
		}
		if st.ECCount != cfg.M {
			return nil, fmt.Errorf("stripe group=%d seq=%d has %d EC rows, want %d",
				key.group, key.stripe, st.ECCount, cfg.M)
		}
		if st.ECState != "ready" {
			return nil, fmt.Errorf("stripe group=%d seq=%d has ec_state=%s, want ready",
				key.group, key.stripe, st.ECState)
		}
		for pos := 0; pos < cfg.K; pos++ {
			if positions[pos] == nil {
				return nil, fmt.Errorf("stripe group=%d seq=%d is missing pos=%d",
					key.group, key.stripe, pos)
			}
		}
		for pos := cfg.K; pos < cfg.K+cfg.M; pos++ {
			if positions[pos] == nil {
				return nil, fmt.Errorf("stripe group=%d seq=%d is missing EC pos=%d",
					key.group, key.stripe, pos)
			}
		}
	}
	if _, err := store.DeleteArcsetReplicas(ctx, arcsetID); err != nil {
		return nil, fmt.Errorf("cleanup arcset replicas: %w", err)
	}
	if err := store.MarkCompleted(ctx, arcsetID); err != nil {
		return nil, err
	}
	return result, nil
}
