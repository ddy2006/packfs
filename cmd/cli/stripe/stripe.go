// Package stripe provides CLI commands for stripe data-plane operations.
package stripe

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/recoverec"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/ddy2006/packfs/internal/stripeops"
	"github.com/ddy2006/packfs/internal/validate"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

// Command returns the stripe parent command.
func Command() *cobra.Command {
	cmd := &cobra.Command{Use: "stripe", Short: "Manage stripes"}
	cmd.AddCommand(listCmd(), showCmd(), padCmd(), ecCmd(), validateCmd(), recoverCmd())
	return cmd
}

func listCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List stripes and derived states",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			state, _ := cmd.Flags().GetString("state")
			limit, _ := cmd.Flags().GetInt("limit")
			offset, _ := cmd.Flags().GetInt("offset")
			opts := stripeops.ListOptions{ArcsetID: id, State: state, Limit: limit, Offset: offset}
			if group >= 0 {
				opts.Group = &group
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := stripeops.List(ctx, pool, opts)
			if err != nil {
				return err
			}
			if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
				return json.NewEncoder(os.Stdout).Encode(res)
			}
			fmt.Println("GROUP\tSTRIPE\tDATA\tPAD\tEC\tPADDED\tEC_STATE\tSTATE")
			for _, st := range res.Stripes {
				fmt.Printf("%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\n",
					st.GroupNo, st.StripeSeq, st.DataCount, st.PadCount, st.ECCount,
					st.PaddedSize, st.ECState, st.State)
			}
			return nil
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", -1, "filter by group number")
	cmd.Flags().String("state", "", "filter: open|full|ec_ready|stale")
	cmd.Flags().Int("limit", 0, "maximum stripes to return")
	cmd.Flags().Int("offset", 0, "number of stripes to skip")
	cmd.Flags().Bool("json", false, "JSON output")
	return cmd
}

func showCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show one stripe layout",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := stripeops.Show(ctx, pool, id, group, stripeSeq)
			if err != nil {
				return err
			}
			if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
				return json.NewEncoder(os.Stdout).Encode(res)
			}
			fmt.Printf("stripe group=%d seq=%d padded_size=%d ec_state=%s state=%s\n",
				res.GroupNo, res.StripeSeq, res.PaddedSize, res.ECState, res.State)
			for _, p := range res.Positions {
				fmt.Printf("  pos=%d type=%s path=%s size=%d checksum=%s replicas=%d online=%d offline=%d staging=%d\n",
					p.Pos, p.Type, p.LogicalPath, p.FileSize, p.Checksum,
					p.Replicas, p.Online, p.Offline, p.Staging)
			}
			return nil
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	cmd.Flags().Bool("json", false, "JSON output")
	return cmd
}

func padCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pad",
		Short: "Create zero-byte PAD shards for one stripe",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := ecbuild.Pad(ctx, pool, ecbuild.Options{
				ArcsetID: id, Group: group, Stripe: stripeSeq, OutputDir: outputDir,
			})
			if err != nil {
				return err
			}
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata",
					fmt.Sprintf("pad-%d-%d-%d", id, group, stripeSeq))
			}
			if err := shardmeta.WriteArcset(metadataOut, res.Shards, res.Replicas); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"arcset_id": id, "group": group, "stripe_seq": stripeSeq,
				"pads": len(res.Shards), "metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	cmd.Flags().String("output-dir", "", "override arcset output root")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	return cmd
}

func ecCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ec",
		Short: "Generate all EC shards for one full stripe",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			chunk, err := chunkFlag(cmd)
			if err != nil {
				return err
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
				ArcsetID: id, Group: group, Stripe: stripeSeq,
				ChunkSize: chunk, OutputDir: outputDir, IOMode: ioMode,
			})
			if err != nil {
				return err
			}
			if metadataOut == "" {
				metadataOut = filepath.Join(".", "metadata",
					fmt.Sprintf("ec-%d-%d-%d", id, group, stripeSeq))
			}
			if err := shardmeta.WriteArcset(metadataOut, res.Shards, res.Replicas); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"arcset_id": id, "group": group, "stripe_seq": stripeSeq,
				"shards": len(res.Shards), "metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	cmd.Flags().String("ec-chunk-size", "8MiB", "streaming EC chunk size")
	cmd.Flags().String("output-dir", "", "override arcset output root")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	cmd.Flags().String("io-mode", "", "EC I/O mode: stream (default) or legacy")
	return cmd
}

func validateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate DATA/PAD shards of one stripe",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			report, err := validate.Run(ctx, pool, validate.Options{
				ArcsetID: id, Group: group, StripeSeq: stripeSeq,
			})
			if err != nil {
				return errors.WrapE(err, "stripe validate")
			}
			if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
				return err
			}
			if report.Failed > 0 {
				return fmt.Errorf("%d DATA shard(s) failed", report.Failed)
			}
			return nil
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	return cmd
}

func recoverCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recover",
		Short: "Rebuild all bad DATA shards of one stripe",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("arcset-id")
			if id <= 0 {
				return errors.NewUsage("--arcset-id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			chunk, err := chunkFlag(cmd)
			if err != nil {
				return err
			}
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			res, err := recoverec.RunStripe(ctx, pool, recoverec.StripeOptions{
				ArcsetID: id, Group: group, StripeSeq: stripeSeq,
				ChunkSize: chunk, OutputDir: outputDir,
			})
			if err != nil {
				return errors.WrapE(err, "stripe recover")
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
					"pos": rec.Pos, "logical_path": rec.LogicalPath, "checksum": rec.Checksum,
				})
			}
			out["recovered"] = recovered
			out["metadata_out"] = metadataOut
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().Int64("arcset-id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	cmd.Flags().String("ec-chunk-size", "8MiB", "streaming EC chunk size")
	cmd.Flags().String("output-dir", "", "override recovery output root")
	cmd.Flags().String("metadata-out", "", "directory for recovered DATA metadata")
	return cmd
}

func chunkFlag(cmd *cobra.Command) (int, error) {
	chunkStr, _ := cmd.Flags().GetString("ec-chunk-size")
	if chunkStr == "" {
		return 0, nil
	}
	v, err := arcsetops.ParseBytes(chunkStr)
	if err != nil {
		return 0, errors.NewUsage(fmt.Sprintf("invalid --ec-chunk-size: %v", err))
	}
	return int(v), nil
}
