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

func deleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete an unregistered dataset from SQLite and PostgreSQL",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			ctx := context.Background()
			sqlDB, err := db.OpenDatasetSQLite(absDB, false)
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
			ds := datasets[0]

			pool, err := db.OpenOptionalPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			if pool != nil {
				defer pool.Close()
				var inArcset bool
				if err := pool.QueryRow(ctx,
					`SELECT EXISTS (
					   SELECT 1 FROM r_arcset_dataset_ref rel
					   JOIN t_dataset_ref d ON d.id = rel.dataset_ref
					   WHERE d.uid = $1::uuid)`, ds.UID).Scan(&inArcset); err != nil {
					return fmt.Errorf("check dataset arcset membership: %w", err)
				}
				if inArcset {
					return fmt.Errorf("dataset %s belongs to an arcset; remove it from the arcset first", ds.UID)
				}
				if _, err := pool.Exec(ctx,
					`DELETE FROM t_dataset_ref WHERE uid = $1::uuid`, ds.UID); err != nil {
					return fmt.Errorf("delete dataset summary: %w", err)
				}
			}
			if err := store.Delete(ctx, ds.ID); err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid": ds.UID,
				"deleted":     true,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	return cmd
}
