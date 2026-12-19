package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/copyops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func copyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "copy",
		Short: "Copy shard files between POSIX-visible roots",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			arcsetID, _ := cmd.Flags().GetInt64("arcset-id")
			dsDB, _ := cmd.Flags().GetString("dataset-db")
			toKind, _ := cmd.Flags().GetString("to-kind")
			toNode, _ := cmd.Flags().GetString("to-node")
			toRoot, _ := cmd.Flags().GetString("to-root")
			fromKind, _ := cmd.Flags().GetString("from-kind")
			fromNode, _ := cmd.Flags().GetString("from-node")
			fromRoot, _ := cmd.Flags().GetString("from-root")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ioMode, _ := cmd.Flags().GetString("io-mode")
			chunkStr, _ := cmd.Flags().GetString("io-chunk-size")
			chunk := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --io-chunk-size: %v", err))
				}
				chunk = int(v)
			}

			if toRoot == "" {
				return errors.NewUsage("--to-root is required")
			}
			if toKind != "global" && toKind != "node" {
				return errors.NewUsage("--to-kind must be global or node")
			}
			if toKind == "node" && toNode == "" {
				return errors.NewUsage("--to-node is required for --to-kind=node")
			}
			filter := location.Filter{
				DatasetSeq: intFlag(cmd, "dataset-seq"),
				Partition:  intFlag(cmd, "partition"),
				GroupNo:    intFlag(cmd, "group"),
				StripeSeq:  intFlag(cmd, "stripe-seq"),
				Pos:        intFlag(cmd, "pos"),
			}

			var shards []location.ShardPath
			var err error
			var accessPool *pgxpool.Pool
			var datasetSQLite string
			if arcsetID > 0 {
				pool, e := db.OpenPostgres(ctx)
				if e != nil {
					return errors.WrapE(e, "open postgres")
				}
				defer pool.Close()
				accessPool = pool
				shards, err = location.ResolveArcset(ctx, pool, arcsetID, filter)
			} else {
				if dsDB == "" {
					dsDB = "./dataset.db"
				}
				absDB, e := filepath.Abs(dsDB)
				if e != nil {
					return errors.WrapE(e, "resolve dataset sqlite path")
				}
				datasetSQLite = absDB
				pool := openOptionalPG(ctx)
				if pool != nil {
					defer pool.Close()
					accessPool = pool
				}
				shards, err = location.ResolveDataset(ctx, absDB, filter, pool)
			}
			if err != nil {
				return err
			}
			if len(shards) == 0 {
				return fmt.Errorf("no shards matched")
			}

			results, err := copyops.Copy(ctx, copyops.Options{
				Shards: shards, ToKind: toKind, ToNode: toNode, ToRoot: toRoot,
				FromKind: fromKind, FromNode: fromNode, FromRoot: fromRoot,
				IOMode: ioMode, ChunkSize: chunk,
			})
			if err != nil {
				return err
			}
			if accessPool != nil {
				if arcsetID > 0 {
					refs := make([]int64, 0, len(shards))
					for _, sh := range shards {
						if sh.Type == "DATA" && sh.DatasetRef > 0 {
							refs = append(refs, sh.DatasetRef)
						}
					}
					touchDatasetRefsAccess(ctx, accessPool, refs)
				} else if datasetSQLite != "" {
					touchDatasetAccess(ctx, accessPool, datasetSQLite)
				}
			}

			if metadataOut != "" {
				if arcsetID > 0 {
					replicas := make([]shardmeta.ReplicaRecord, 0, len(results))
					for i, res := range results {
						sh := shards[i]
						replicas = append(replicas, shardmeta.ReplicaRecord{
							ArcsetID: arcsetID, Partition: sh.Partition, StripeSeq: sh.StripeSeq,
							Pos: sh.Pos, Kind: res.TargetKind, NodeIP: res.TargetNode,
							Root: res.TargetRoot, RelPath: res.LogicalPath,
							State: "online",
						})
					}
					if err := shardmeta.WriteArcsetReplicas(metadataOut, replicas); err != nil {
						return err
					}
				} else {
					replicas := make([]shardmeta.ReplicaRecord, 0, len(results))
					for i, res := range results {
						sh := shards[i]
						replicas = append(replicas, shardmeta.ReplicaRecord{
							DatasetUID: sh.DatasetUID, DatasetSeq: sh.DatasetSeq,
							Kind: res.TargetKind, NodeIP: res.TargetNode,
							Root: res.TargetRoot, RelPath: res.LogicalPath,
							State: "online",
						})
					}
					if err := shardmeta.WriteDatasetReplicas(metadataOut, replicas); err != nil {
						return err
					}
				}
			}
			return json.NewEncoder(os.Stdout).Encode(results)
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID (use PG instead of dataset SQLite)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().Int("partition", -1, "filter by partition")
	cmd.Flags().Int("group", -1, "filter by group_no")
	cmd.Flags().Int("stripe-seq", -1, "filter by stripe_seq")
	cmd.Flags().Int("pos", -1, "filter by position")
	cmd.Flags().String("to-kind", "global", "target replica kind: global / node")
	cmd.Flags().String("to-node", "", "target node IP for --to-kind=node")
	cmd.Flags().String("to-root", "", "target POSIX root")
	cmd.Flags().String("from-kind", "", "source replica kind filter")
	cmd.Flags().String("from-node", "", "source node IP filter")
	cmd.Flags().String("from-root", "", "source root filter")
	cmd.Flags().String("metadata-out", "", "directory for replicas.tsv")
	cmd.Flags().String("io-mode", "", "copy I/O mode: stream (default) or legacy")
	cmd.Flags().String("io-chunk-size", "8MiB", "copy chunk size")
	return cmd
}
