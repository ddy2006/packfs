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

func importShardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-shard",
		Short: "Register one packed DATA shard in an arcset (metadata only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			uid, _ := cmd.Flags().GetString("dataset-uid")
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			if metadataDir != "" {
				n, err := arcsetops.ImportRecoveredData(ctx, pool, id, metadataDir)
				if err != nil {
					return errors.WrapE(err, "arcset import-shard")
				}
				return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
			}
			if uid == "" {
				return errors.NewUsage("--dataset-uid is required")
			}
			if seq < 0 {
				return errors.NewUsage("--dataset-seq is required")
			}
			n, err := builddata.BuildData(ctx, pool, builddata.Options{
				ArcsetID: id, DatasetUID: uid, DatasetSeq: &seq,
			})
			if err != nil {
				return errors.WrapE(err, "arcset import-shard")
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("dataset-uid", "", "dataset UID")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().String("dataset-db", "", "optional dataset SQLite path for verification")
	cmd.Flags().String("metadata-dir", "", "optional shard pack metadata directory")
	return cmd
}

func importDataCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-data",
		Short: "Register all packed DATA shards in an arcset (metadata only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			uid, _ := cmd.Flags().GetString("dataset-uid")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			n, err := builddata.BuildData(ctx, pool, builddata.Options{
				ArcsetID: id, DatasetUID: uid,
			})
			if err != nil {
				return errors.WrapE(err, "arcset import-data")
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("dataset-uid", "", "only import one dataset by uid")
	cmd.Flags().String("dataset-db", "", "optional dataset SQLite path for verification")
	return cmd
}
