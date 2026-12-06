package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/recoverec"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func recoverCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Reconstruct a missing shard from its stripe (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			shardFile, _ := cmd.Flags().GetString("shard-file")
			target, _ := cmd.Flags().GetString("target")
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ioMode, _ := cmd.Flags().GetString("io-mode")
			chunkStr, _ := cmd.Flags().GetString("ec-chunk-size")
			chunk := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --ec-chunk-size: %v", err))
				}
				chunk = int(v)
			}

			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := recoverec.RunData(ctx, pool, recoverec.DataOptions{
				ArcsetID: id, ShardFile: shardFile,
				Group: intFlag(cmd, "group"), Stripe: intFlag(cmd, "stripe-seq"),
				Pos: intFlag(cmd, "pos"), Target: target, ChunkSize: chunk,
				OutputDir: outputDir, IOMode: ioMode,
			})
			if err != nil {
				return err
			}
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata", fmt.Sprintf("recover-%d-%d", id, res.Shard.Pos))
			}
			if res.Shard.Type == "DATA" {
				if err := shardmeta.WriteArcsetData(metadataOut, res.Shard, res.Replicas); err != nil {
					return err
				}
			} else {
				if err := shardmeta.WriteArcset(metadataOut, []shardmeta.ShardRecord{res.Shard}, res.Replicas); err != nil {
					return err
				}
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"arcset_id": id, "type": res.Shard.Type, "logical_path": res.Shard.LogicalPath,
				"sha256": res.Shard.SHA256, "metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().String("shard-file", "", "lost shard logical path (relative to arcset root)")
	cmd.Flags().Int("group", -1, "group_no")
	cmd.Flags().Int("stripe-seq", -1, "stripe seq")
	cmd.Flags().Int("pos", -1, "position")
	cmd.Flags().String("target", "all", "recover target: data / ec / all (data/ec read k survivors)")
	cmd.Flags().String("ec-chunk-size", "8MiB", "streaming EC chunk size")
	cmd.Flags().String("output-dir", "", "override recovery output root")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	cmd.Flags().String("io-mode", "", "recovery I/O mode: stream (default) or legacy")
	return cmd
}
