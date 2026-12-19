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

func markBuiltCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mark-built",
		Short: "Validate DATA shards and mark a dataset built",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			absPath, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			ioMode, _ := cmd.Flags().GetString("io-mode")
			ctx := context.Background()
			pool, err := db.OpenOptionalPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			if pool != nil {
				defer pool.Close()
			}
			ds, count, err := datasetops.MarkBuiltWithOptions(ctx, absPath,
				datasetops.MarkBuiltOptions{IOMode: ioMode, Pool: pool})
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid": ds.UID,
				"status":      "built",
				"shard_count": count,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite")
	cmd.Flags().String("io-mode", "", "stream (default, metadata checks) or legacy (re-read checksum)")
	return cmd
}
