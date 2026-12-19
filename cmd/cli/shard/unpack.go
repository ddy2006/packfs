package shard

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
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
			ioMode, _ := cmd.Flags().GetString("io-mode")
			chunkStr, _ := cmd.Flags().GetString("io-chunk-size")
			chunk := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --io-chunk-size: %v", err))
				}
				chunk = int(v)
			}
			unpackOpts := shard.UnpackOptions{IOMode: ioMode, ChunkSize: chunk}
			ctx := context.Background()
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
				sh, err := shardStore.FindBySeq(ctx, ds.ID, seq)
				if err != nil {
					return err
				}
				pool := openOptionalPG(ctx)
				if pool != nil {
					defer pool.Close()
				}
				shards, err := location.ResolveDataset(ctx, absDB, location.Filter{DatasetSeq: &seq}, pool)
				if err != nil {
					return err
				}
				if len(shards) != 1 || !shards[0].Available() {
					return fmt.Errorf("shard %d has no available replica (NEED_STAGE)", seq)
				}
				path := ""
				for _, r := range shards[0].Replicas {
					if r.Available {
						path = r.Path
						break
					}
				}
				count, err := shard.UnpackShardFileWithOptions(ctx, shardStore, sh.ID,
					path, targetRoot, compress, format, unpackOpts)
				if err != nil {
					return err
				}
				touchDatasetAccess(ctx, pool, absDB)
				fmt.Printf("unpacked %d files from shard %d\n", count, seq)
				return nil
			}

			pool := openOptionalPG(ctx)
			if pool != nil {
				defer pool.Close()
			}
			resolved, err := location.ResolveDataset(ctx, absDB, location.Filter{}, pool)
			if err != nil {
				return err
			}
			resolvedPaths := make(map[string]string, len(resolved))
			for _, sp := range resolved {
				for _, r := range sp.Replicas {
					if r.Available {
						resolvedPaths[sp.LogicalPath] = r.Path
						break
					}
				}
			}
			count, err := shard.UnpackDatasetWithResolvedPaths(ctx, shardStore, ds.ID,
				shardRoot, resolvedPaths, targetRoot, compress, format, unpackOpts)
			if err != nil {
				return err
			}
			touchDatasetAccess(ctx, pool, absDB)
			fmt.Printf("unpacked %d files from dataset %s\n", count, ds.UID)
			return nil
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("dataset-seq", -1, "unpack only one shard")
	cmd.Flags().String("target-root", "", "target root directory")
	cmd.Flags().String("io-mode", "", "unpack I/O mode: stream (default) or legacy")
	cmd.Flags().String("io-chunk-size", "8MiB", "unpack chunk size")
	return cmd
}
