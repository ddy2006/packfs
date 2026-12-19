package dataset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func registerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "register",
		Short: "Register or refresh a dataset summary in PostgreSQL",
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
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			summary, err := datasetreg.Sync(ctx, pool, absDB)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid": summary.UID,
				"dataset_ref": summary.DatasetRefID,
				"status":      summary.Status,
				"shard_count": summary.ShardCount,
				"shard_bytes": summary.ShardBytes,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	return cmd
}

func syncCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Register or refresh all dataset summaries found under a directory",
		RunE: func(cmd *cobra.Command, args []string) error {
			dir, _ := cmd.Flags().GetString("dataset-dir")
			if dir == "" {
				dir = "."
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			infos, err := datasetops.Scan(ctx, dir)
			if err != nil {
				return errors.WrapE(err, "scan datasets")
			}
			registered := 0
			totalShards := 0
			for _, info := range infos {
				summary, err := datasetreg.Sync(ctx, pool, info.SQLitePath)
				if err != nil {
					return fmt.Errorf("register dataset %s: %w", info.Dataset.UID, err)
				}
				registered++
				totalShards += summary.ShardCount
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"datasets": registered,
				"shards":   totalShards,
			})
		},
	}
	cmd.Flags().String("dataset-dir", ".", "directory containing flat *.db or <dataset_key>/dataset.db")
	return cmd
}

func touchAccessCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "touch-access",
		Short: "Update a dataset's last_access_at in PostgreSQL",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			uid, _ := cmd.Flags().GetString("dataset-uid")
			if dbPath != "" && uid != "" {
				return errors.NewUsage("--dataset-db and --dataset-uid are mutually exclusive")
			}
			if dbPath == "" && uid == "" {
				dbPath = "./dataset.db"
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			now := time.Now().UTC()
			if uid != "" {
				found, err := datasetreg.TouchAccess(ctx, pool, uid, now)
				if err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("dataset %s is not registered in postgres", uid)
				}
				return json.NewEncoder(os.Stdout).Encode(map[string]any{
					"dataset_uid": uid,
					"updated":     true,
				})
			}
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			datasetUID, err := datasetreg.TouchAccessForSQLite(ctx, pool, absDB, now)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid": datasetUID,
				"updated":     true,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().String("dataset-uid", "", "dataset UID (for direct PG updates)")
	return cmd
}
