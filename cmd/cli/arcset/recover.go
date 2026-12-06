package arcset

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
		Short: "Rebuild missing DATA shards of one stripe (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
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
			res, err := recoverec.RunStripe(ctx, pool, recoverec.StripeOptions{
				ArcsetID: id, Group: group, StripeSeq: stripeSeq,
				ChunkSize: chunk, OutputDir: mustString(cmd, "output-dir"),
			})
			if err != nil {
				return errors.WrapE(err, "arcset recover")
			}
			out := map[string]any{
				"arcset_id": id, "group": group, "stripe_seq": stripeSeq,
				"survivors": res.Survivors,
			}
			if len(res.Recovered) == 0 {
				out["recovered"] = []map[string]any{}
				out["metadata_out"] = ""
				return json.NewEncoder(os.Stdout).Encode(out)
			}
			metadataOut := mustString(cmd, "metadata-out")
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata",
					fmt.Sprintf("recover-%d-%d-%d", id, group, stripeSeq))
			}
			if err := shardmeta.WriteArcsetDataShards(metadataOut, res.Recovered, res.Replicas); err != nil {
				return err
			}
			recovered := make([]map[string]any, 0, len(res.Recovered))
			for _, rec := range res.Recovered {
				recovered = append(recovered, map[string]any{
					"pos": rec.Pos, "logical_path": rec.LogicalPath, "sha256": rec.SHA256,
				})
			}
			out["recovered"] = recovered
			out["metadata_out"] = metadataOut
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	cmd.Flags().String("ec-chunk-size", "8MiB", "streaming EC chunk size")
	cmd.Flags().String("output-dir", "", "override recovery output root")
	cmd.Flags().String("metadata-out", "", "directory for recovered DATA metadata")
	return cmd
}

func mustString(cmd *cobra.Command, name string) string {
	v, _ := cmd.Flags().GetString(name)
	return v
}
