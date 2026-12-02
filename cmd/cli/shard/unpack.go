package shard

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func unpackCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "unpack",
		Short: "Unpack dataset DATA shards into original files",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			targetRoot, _ := cmd.Flags().GetString("target-root")
			if targetRoot == "" {
				return errors.NewUsage("--target-root is required")
			}
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			dsDB, err := db.OpenDatasetSQLite(absDB, true)
			if err != nil {
				return errors.WrapE(err, "open dataset sqlite", "path", absDB)
			}
			defer dsDB.Close()

			store := dataset.NewDatasetStore(dsDB)
			ds, err := datasetops.FindSingle(context.Background(), store)
			if err != nil {
				return err
			}
			shardRoot, _ := ds.Metadata["shard_root"].(string)
			if shardRoot == "" {
				shardRoot = filepath.Join(filepath.Dir(absDB), "shard")
			}
			format, _ := ds.Metadata["format"].(string)
			if format == "" {
				format = "bin"
			}
			compress, _ := ds.Metadata["compress"].(string)
			shardStore := shard.NewDatasetStore(dsDB)

			if seq >= 0 {
				sh, err := shardStore.FindBySeq(context.Background(), ds.ID, seq)
				if err != nil {
					return err
				}
				path := filepath.Join(shardRoot, sh.FilePath)
				shards, err := location.ResolveDataset(context.Background(), absDB, location.Filter{DatasetSeq: &seq}, nil)
				if err == nil && len(shards) == 1 {
					for _, r := range shards[0].Replicas {
						if r.Available {
							path = r.Path
							break
						}
					}
				}
				count, err := shard.UnpackShardFile(context.Background(), shardStore, sh.ID,
					path, targetRoot, compress, format)
				if err != nil {
					return err
				}
				fmt.Printf("unpacked %d files from shard %d\n", count, seq)
				return nil
			}

			count, err := shard.UnpackDataset(context.Background(), shardStore, ds.ID,
				shardRoot, targetRoot, compress, format)
			if err != nil {
				return err
			}
			fmt.Printf("unpacked %d files from dataset %s\n", count, ds.UID)
			return nil
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("dataset-seq", -1, "unpack only one shard")
	cmd.Flags().String("target-root", "", "target root directory")
	return cmd
}
