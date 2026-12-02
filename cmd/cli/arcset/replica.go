package arcset

import (
	"context"
	"encoding/json"
	"os"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func addReplicaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add-replica",
		Short: "Register arcset shard replicas from replicas.tsv",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			if metadataDir == "" {
				return errors.NewUsage("--metadata-dir is required")
			}
			replicas, err := shardmeta.ReadArcsetReplicas(metadataDir)
			if err != nil {
				return err
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			store := arcset.NewPGStore(pool)
			n := 0
			for _, rec := range replicas {
				sh, err := store.FindShardByPlacement(ctx, id, rec.Partition, rec.StripeSeq, rec.Pos)
				if err != nil {
					return err
				}
				if sh == nil {
					return errors.NewUsage("shard not found at placement")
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
					return err
				}
				n++
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"replicas": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("metadata-dir", "", "directory containing replicas.tsv")
	return cmd
}

func removeReplicaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove-replica",
		Short: "Delete arcset shard replicas by placement and key",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			partition, _ := cmd.Flags().GetInt("partition")
			stripe, _ := cmd.Flags().GetInt("stripe-seq")
			pos, _ := cmd.Flags().GetInt("pos")
			kind, _ := cmd.Flags().GetString("kind")
			node, _ := cmd.Flags().GetString("node")
			root, _ := cmd.Flags().GetString("root")

			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			store := arcset.NewPGStore(pool)
			sh, err := store.FindShardByPlacement(ctx, id, partition, stripe, pos)
			if err != nil {
				return err
			}
			if sh == nil {
				return errors.NewUsage("shard not found at placement")
			}
			n, err := store.DeleteShardReplicasByKey(ctx, sh.ID, kind, node, root)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"removed": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().Int("partition", -1, "partition")
	cmd.Flags().Int("stripe-seq", -1, "stripe seq")
	cmd.Flags().Int("pos", -1, "position")
	cmd.Flags().String("kind", "", "replica kind filter")
	cmd.Flags().String("node", "", "node IP filter")
	cmd.Flags().String("root", "", "root filter")
	return cmd
}
