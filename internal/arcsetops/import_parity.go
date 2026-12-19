package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportParity consumes shards.tsv/replicas.tsv from stripe ec or stripe pad.
func ImportParity(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, metadataDir string) (int, error) {
	shards, replicas, err := shardmeta.ReadArcset(metadataDir)
	if err != nil {
		return 0, err
	}
	if len(shards) == 0 {
		return 0, nil
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return 0, fmt.Errorf("find arcset: %w", err)
	}
	cfg, err := ec.ParseConfig(metaString(a.Metadata, "ec"))
	if err != nil {
		return 0, fmt.Errorf("parse arcset ec: %w", err)
	}
	if cfg.M == 0 {
		return 0, fmt.Errorf("arcset has no parity (m=0)")
	}
	shardMaxBytes := metaInt64(a.Metadata, "shard_max_bytes")
	if shardMaxBytes <= 0 {
		return 0, fmt.Errorf("arcset metadata is missing shard_max_bytes")
	}
	existing, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return 0, err
	}
	dataByStripe := map[[2]int][]*arcset.ShardRow{}
	for _, row := range existing {
		if row.Type != "DATA" || row.GroupNo == nil || row.StripeSeq == nil {
			continue
		}
		key := [2]int{*row.GroupNo, *row.StripeSeq}
		dataByStripe[key] = append(dataByStripe[key], row)
	}

	type stripeKey struct{ group, stripe int }
	groups := map[stripeKey][]shardmeta.ShardRecord{}
	for _, s := range shards {
		if s.ArcsetID != 0 && s.ArcsetID != arcsetID {
			return 0, fmt.Errorf("metadata belongs to arcset %d, not %d", s.ArcsetID, arcsetID)
		}
		if s.Type != "EC" && s.Type != "PAD" {
			return 0, fmt.Errorf("arcset import-parity only accepts EC/PAD, got %s", s.Type)
		}
		if s.FileSize > shardMaxBytes {
			return 0, fmt.Errorf("shard %s size %d exceeds shard_max_bytes %d",
				s.LogicalPath, s.FileSize, shardMaxBytes)
		}
		key := stripeKey{s.GroupNo, s.StripeSeq}
		groups[key] = append(groups[key], s)
	}

	imported := 0
	for key, records := range groups {
		st, err := store.FindStripe(ctx, arcsetID, key.group, key.stripe)
		if err != nil {
			return imported, err
		}
		if st == nil {
			return imported, fmt.Errorf("stripe group=%d seq=%d not found; run arcset import-data-shard for the DATA shards first",
				key.group, key.stripe)
		}
		hasEC, hasPAD := false, false
		for _, rec := range records {
			if rec.Type == "EC" {
				hasEC = true
			} else {
				hasPAD = true
			}
		}
		if hasEC {
			if _, err := store.DeleteECShardsForStripe(ctx, st.ID); err != nil {
				return imported, err
			}
		}
		if hasPAD {
			if _, err := store.DeletePADShardsForStripe(ctx, st.ID); err != nil {
				return imported, err
			}
			// A PAD-only import means the stripe is no longer EC-complete.
			// Drop old EC rows so the pending state cannot coexist with them.
			if !hasEC && (st.ECCount > 0 || st.ECState == "ready" || st.ECState == "stale") {
				if _, err := store.DeleteECShardsForStripe(ctx, st.ID); err != nil {
					return imported, err
				}
			}
		}
		padded := int64(0)
		ecCount := 0
		for _, rec := range records {
			if rec.PaddedSize > padded {
				padded = rec.PaddedSize
			}
			if rec.Type == "EC" {
				ecCount++
			}
			meta := map[string]any{
				"padded_size":   rec.PaddedSize,
				"original_size": rec.OriginalSize,
			}
			sum := rec.Checksum
			row := &arcset.ShardRow{
				StripeID:  st.ID,
				ArcsetID:  arcsetID,
				StripeSeq: intPtr(rec.StripeSeq),
				GroupNo:   intPtr(rec.GroupNo),
				Pos:       intPtr(rec.Pos),
				Partition: intPtr(rec.Partition),
				FilePath:  rec.LogicalPath,
				FileSize:  rec.FileSize,
				Type:      rec.Type,
				Metadata:  meta,
				Checksum:  &sum,
			}
			if err := store.InsertShard(ctx, row); err != nil {
				return imported, err
			}
			imported++
		}
		if ecCount > cfg.M {
			return imported, fmt.Errorf("stripe group=%d seq=%d has %d EC rows, want at most %d",
				key.group, key.stripe, ecCount, cfg.M)
		}
		if padded > 0 {
			if err := store.SetStripePaddedSize(ctx, st.ID, padded); err != nil {
				return imported, err
			}
			for _, row := range dataByStripe[[2]int{key.group, key.stripe}] {
				md := row.Metadata
				if md == nil {
					md = map[string]any{}
				}
				md["padded_size"] = padded
				md["original_size"] = row.FileSize
				md["data_bytes"] = row.FileSize
				if err := store.UpdateShardMetadata(ctx, row.ID, md); err != nil {
					return imported, err
				}
			}
		}
		state := "pending"
		if ecCount == cfg.M {
			state = "ready"
		}
		if err := store.SetStripeECState(ctx, st.ID, state); err != nil {
			return imported, err
		}
	}

	for _, rec := range replicas {
		if rec.ArcsetID != 0 && rec.ArcsetID != arcsetID {
			return imported, fmt.Errorf("metadata belongs to arcset %d, not %d", rec.ArcsetID, arcsetID)
		}
		if !supportedReplicaKind(rec.Kind) {
			continue
		}
		row, err := store.FindShardByPlacement(ctx, arcsetID, rec.Partition, rec.StripeSeq, rec.Pos)
		if err != nil {
			return imported, err
		}
		if row == nil {
			return imported, fmt.Errorf("EC/PAD shard not found at partition=%d stripe=%d pos=%d",
				rec.Partition, rec.StripeSeq, rec.Pos)
		}
		if isCanonicalArcsetReplica(a, row, rec.Kind, rec.Root, rec.RelPath) {
			continue
		}
		var node *string
		if rec.NodeIP != "" {
			v := rec.NodeIP
			node = &v
		}
		if err := store.UpsertShardReplica(ctx, &arcset.ReplicaRow{
			ShardID: row.ID, Kind: rec.Kind, NodeIP: node, Root: rec.Root,
			RelPath: rec.RelPath, State: rec.State, Priority: rec.Priority,
		}); err != nil {
			return imported, err
		}
	}
	return imported, nil
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func intPtr(v int) *int { return &v }
