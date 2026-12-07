package arcset

import (
	"context"
	"encoding/json"
	"os"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func importDataCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-data",
		Short: "Register packed DATA shards in an arcset (metadata only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			uid, _ := cmd.Flags().GetString("dataset-uid")
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			if seq >= 0 && uid == "" {
				return errors.NewUsage("--dataset-seq requires --dataset-uid")
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			opts := builddata.Options{ArcsetID: id, DatasetUID: uid}
			if seq >= 0 {
				opts.DatasetSeq = &seq
			}
			n, err := builddata.BuildData(ctx, pool, opts)
			if err != nil {
				return errors.WrapE(err, "arcset import-data")
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("dataset-uid", "", "only import one dataset by uid")
	cmd.Flags().Int("dataset-seq", -1, "only import one dataset-local shard; requires --dataset-uid")
	return cmd
}

func importRecoveredCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-recovered",
		Short: "Import recovered DATA metadata into an arcset",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			if metadataDir == "" {
				return errors.NewUsage("--metadata-dir is required")
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			n, err := arcsetops.ImportRecoveredData(ctx, pool, id, metadataDir)
			if err != nil {
				return errors.WrapE(err, "arcset import-recovered")
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("metadata-dir", "", "directory containing shards.tsv and replicas.tsv")
	return cmd
}
