package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportEC consumes shards.tsv/replicas.tsv from shard ec or shard pad.
func ImportEC(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, metadataDir string) (int, error) {
	shards, replicas, err := shardmeta.ReadArcset(metadataDir)
	if err != nil {
		return 0, err
	}
	if len(shards) == 0 {
		return 0, nil
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByID(ctx, arcsetID)
	if err != nil {
		return 0, fmt.Errorf("find arcset: %w", err)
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
			return 0, fmt.Errorf("arcset import-ec only accepts EC/PAD, got %s", s.Type)
		}
		key := stripeKey{s.GroupNo, s.StripeSeq}
		groups[key] = append(groups[key], s)
	}

	imported := 0
	for key, records := range groups {
		if err := store.DeleteECAndPADShards(ctx, arcsetID, key.group, key.stripe); err != nil {
			return imported, err
		}
		padded := int64(0)
		for _, rec := range records {
			if rec.PaddedSize > padded {
				padded = rec.PaddedSize
			}
			meta := map[string]any{
				"padded_size":   rec.PaddedSize,
				"original_size": rec.OriginalSize,
			}
			sha := rec.SHA256
			row := &arcset.ShardRow{
				ArcsetID:  arcsetID,
				StripeSeq: intPtr(rec.StripeSeq),
				GroupNo:   intPtr(rec.GroupNo),
				Pos:       intPtr(rec.Pos),
				Partition: intPtr(rec.Partition),
				FilePath:  rec.LogicalPath,
				FileSize:  rec.FileSize,
				Type:      rec.Type,
				Metadata:  meta,
				SHA256:    &sha,
			}
			if err := store.InsertShard(ctx, row); err != nil {
				return imported, err
			}
			imported++
		}
		if padded > 0 {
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
	}

	for _, rec := range replicas {
		if rec.ArcsetID != 0 && rec.ArcsetID != arcsetID {
			return imported, fmt.Errorf("metadata belongs to arcset %d, not %d", rec.ArcsetID, arcsetID)
		}
		row, err := store.FindShardByPlacement(ctx, arcsetID, rec.Partition, rec.StripeSeq, rec.Pos)
		if err != nil {
			return imported, err
		}
		if row == nil {
			return imported, fmt.Errorf("EC/PAD shard not found at partition=%d stripe=%d pos=%d",
				rec.Partition, rec.StripeSeq, rec.Pos)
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
	_ = a
	return imported, nil
}

func intPtr(v int) *int { return &v }
