package arcsetops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AddReplica consumes replicas.tsv from shard copy and registers copies for
// existing arcset shards. It never moves shard files.
func AddReplica(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, metadataDir string) (int, error) {
	replicas, err := shardmeta.ReadArcsetReplicas(metadataDir)
	if err != nil {
		return 0, err
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return 0, fmt.Errorf("find arcset: %w", err)
	}
	n := 0
	for _, rec := range replicas {
		if rec.ArcsetID != 0 && rec.ArcsetID != arcsetID {
			return n, fmt.Errorf("metadata belongs to arcset %d, not %d", rec.ArcsetID, arcsetID)
		}
		if !supportedReplicaKind(rec.Kind) {
			continue
		}
		sh, err := store.FindShardByPlacement(ctx, arcsetID, rec.Partition, rec.StripeSeq, rec.Pos)
		if err != nil {
			return n, err
		}
		if sh == nil {
			return n, fmt.Errorf("shard not found at partition=%d stripe=%d pos=%d",
				rec.Partition, rec.StripeSeq, rec.Pos)
		}
		if isCanonicalArcsetReplica(a, sh, rec.Kind, rec.Root, rec.RelPath) {
			continue
		}
		var node *string
		if rec.NodeIP != "" {
			v := rec.NodeIP
			node = &v
		}
		if err := store.UpsertShardReplica(ctx, &arcset.ReplicaRow{
			ShardID: sh.ID, Kind: rec.Kind, NodeIP: node, Root: rec.Root,
			RelPath: rec.RelPath, State: rec.State, Priority: rec.Priority,
		}); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
