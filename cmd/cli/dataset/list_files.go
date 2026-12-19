package dataset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func listFilesCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list-files",
		Short: "List dataset files from dataset SQLite",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			limit, _ := cmd.Flags().GetInt("limit")
			offset, _ := cmd.Flags().GetInt("offset")
			if limit <= 0 {
				limit = 100
			}
			if offset < 0 {
				return errors.NewUsage("--offset must be non-negative")
			}
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			ctx := context.Background()
			sqlDB, err := db.OpenDatasetSQLite(absDB, true)
			if err != nil {
				return err
			}
			defer sqlDB.Close()

			store := dataset.NewDatasetStore(sqlDB)
			datasets, err := store.Find(ctx, dataset.Filter{})
			if err != nil {
				return err
			}
			if len(datasets) == 0 {
				return fmt.Errorf("dataset not found in %s", absDB)
			}
			files, total, err := store.ListFilesPage(ctx, datasets[0].ID, limit, offset)
			if err != nil {
				return err
			}
			if files == nil {
				files = []*dataset.File{}
			}
			out := map[string]any{
				"files":  files,
				"total":  total,
				"limit":  limit,
				"offset": offset,
			}
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("limit", 100, "maximum files to return")
	cmd.Flags().Int("offset", 0, "number of files to skip")
	return cmd
}
