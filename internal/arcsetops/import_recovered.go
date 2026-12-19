package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportRecoveredData consumes stripe recover output for DATA shards.
func ImportRecoveredData(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, metadataDir string) (int, error) {
	shards, replicas, err := shardmeta.ReadArcsetData(metadataDir)
	if err != nil {
		return 0, err
	}
	if len(shards) == 0 {
		return 0, fmt.Errorf("metadata contains no recovered DATA rows")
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
	shardMaxBytes := metaInt64(a.Metadata, "shard_max_bytes")
	if shardMaxBytes <= 0 {
		return 0, fmt.Errorf("arcset metadata is missing shard_max_bytes")
	}
	imported := 0
	for _, rec := range shards {
		if rec.Type != "DATA" {
			return imported, fmt.Errorf("recovered import expects DATA, got %s", rec.Type)
		}
		if rec.FileSize > shardMaxBytes {
			return imported, fmt.Errorf("shard %s size %d exceeds shard_max_bytes %d",
				rec.LogicalPath, rec.FileSize, shardMaxBytes)
		}
		ref, err := store.FindDatasetRefByUID(ctx, rec.DatasetUID)
		if err != nil {
			return imported, err
		}
		if ref == nil {
			return imported, fmt.Errorf("dataset %s is not registered", rec.DatasetUID)
		}
		row, err := store.FindDataShard(ctx, arcsetID, ref.ID, rec.DatasetSeq)
		if err != nil {
			return imported, err
		}
		if row == nil {
			return imported, fmt.Errorf("DATA shard dataset=%s seq=%d not found", rec.DatasetUID, rec.DatasetSeq)
		}
		row.FilePath = rec.LogicalPath
		row.FileSize = rec.FileSize
		sum := rec.Checksum
		row.Checksum = &sum
		if row.Metadata == nil {
			row.Metadata = map[string]any{}
		}
		row.Metadata["padded_size"] = rec.PaddedSize
		row.Metadata["original_size"] = rec.OriginalSize
		row.Metadata["data_bytes"] = rec.OriginalSize
		if err := store.UpdateShardData(ctx, row); err != nil {
			return imported, err
		}
		if cfg.M > 0 {
			st, err := store.FindStripeByID(ctx, row.StripeID)
			if err != nil {
				return imported, err
			}
			if st != nil && (st.ECCount > 0 || st.ECState == "ready" || st.ECState == "stale") {
				if _, err := store.DeleteECShardsForStripe(ctx, st.ID); err != nil {
					return imported, err
				}
				if err := store.MarkStripeStale(ctx, st.ID); err != nil {
					return imported, err
				}
			}
		}
		imported++
	}
	for _, rec := range replicas {
		if !supportedReplicaKind(rec.Kind) {
			continue
		}
		row, err := store.FindShardByPlacement(ctx, arcsetID, rec.Partition, rec.StripeSeq, rec.Pos)
		if err != nil {
			return imported, err
		}
		if row == nil {
			return imported, fmt.Errorf("shard not found at partition=%d stripe=%d pos=%d",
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
