package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportRecoveredData consumes shard recover output for a DATA shard.
func ImportRecoveredData(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, metadataDir string) (int, error) {
	shards, replicas, err := shardmeta.ReadArcsetData(metadataDir)
	if err != nil {
		return 0, err
	}
	if len(shards) == 0 {
		return 0, fmt.Errorf("metadata contains no recovered DATA rows")
	}
	store := arcset.NewPGStore(pool)
	imported := 0
	for _, rec := range shards {
		if rec.Type != "DATA" {
			return imported, fmt.Errorf("recovered import expects DATA, got %s", rec.Type)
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
		sha := rec.SHA256
		row.SHA256 = &sha
		if row.Metadata == nil {
			row.Metadata = map[string]any{}
		}
		row.Metadata["padded_size"] = rec.PaddedSize
		row.Metadata["original_size"] = rec.OriginalSize
		row.Metadata["data_bytes"] = rec.OriginalSize
		if err := store.UpdateShardData(ctx, row); err != nil {
			return imported, err
		}
		imported++
	}
	for _, rec := range replicas {
		row, err := store.FindShardByPlacement(ctx, arcsetID, rec.Partition, rec.StripeSeq, rec.Pos)
		if err != nil {
			return imported, err
		}
		if row == nil {
			return imported, fmt.Errorf("shard not found at partition=%d stripe=%d pos=%d",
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
	return imported, nil
}
