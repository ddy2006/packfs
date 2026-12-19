package dataset

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func importShardCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-shard",
		Short: "Import packed shard metadata into dataset SQLite",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			if metadataDir == "" {
				return errors.NewUsage("--metadata-dir is required")
			}
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			ctx := context.Background()
			pool, err := db.OpenOptionalPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			if pool != nil {
				defer pool.Close()
			}
			res, err := datasetops.ImportShardWithOptions(ctx, absDB, metadataDir,
				datasetops.ImportOptions{Pool: pool})
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid": res.DatasetUID,
				"shards":      res.Shards,
				"replicas":    res.Replicas,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().String("metadata-dir", "", "directory containing shards.tsv and replicas.tsv")
	return cmd
}
