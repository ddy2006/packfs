package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func ecCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ec",
		Short: "Encode EC shards for full stripes (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			chunkStr, _ := cmd.Flags().GetString("ec-chunk-size")
			chunk := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --ec-chunk-size: %v", err))
				}
				chunk = int(v)
			}
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ioMode, _ := cmd.Flags().GetString("io-mode")

			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := ecbuild.EC(ctx, pool, ecbuild.Options{
				ArcsetID: id, Group: intFlag(cmd, "group"), Stripe: intFlag(cmd, "stripe-seq"),
				ChunkSize: chunk, OutputDir: outputDir, IOMode: ioMode,
			})
			if err != nil {
				return err
			}
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata", fmt.Sprintf("ec-%d", id))
			}
			if err := shardmeta.WriteArcset(metadataOut, res.Shards, res.Replicas); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"arcset_id": id, "shards": len(res.Shards), "metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", -1, "group_no filter")
	cmd.Flags().Int("stripe-seq", -1, "stripe seq filter")
	cmd.Flags().String("ec-chunk-size", "8MiB", "streaming EC chunk size")
	cmd.Flags().String("output-dir", "", "override arcset output root")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	cmd.Flags().String("io-mode", "", "EC I/O mode: stream (default) or legacy")
	return cmd
}

func padCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pad",
		Short: "Create zero-byte PAD shards for incomplete stripes (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := ecbuild.Pad(ctx, pool, ecbuild.Options{
				ArcsetID: id, Group: intFlag(cmd, "group"), Stripe: intFlag(cmd, "stripe-seq"),
				OutputDir: outputDir,
			})
			if err != nil {
				return err
			}
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata", fmt.Sprintf("pad-%d", id))
			}
			if err := shardmeta.WriteArcset(metadataOut, res.Shards, res.Replicas); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"arcset_id": id, "pads": len(res.Shards), "metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", -1, "group_no filter")
	cmd.Flags().Int("stripe-seq", -1, "stripe seq filter")
	cmd.Flags().String("output-dir", "", "override arcset output root")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	return cmd
}
