package dataset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func createCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create dataset",
		RunE: func(cmd *cobra.Command, args []string) error {
			rootDir, _ := cmd.Flags().GetString("root-dir")
			if rootDir == "" {
				return errors.NewUsage("--root-dir is required")
			}
			name, _ := cmd.Flags().GetString("name")
			format, _ := cmd.Flags().GetString("format")
			compress, _ := cmd.Flags().GetString("compress")
			shardMaxBytes, _ := cmd.Flags().GetInt64("shard-max-bytes")
			if shardMaxBytes <= 0 {
				return errors.NewUsage("--shard-max-bytes is required and must be positive")
			}
			datasetDB, _ := cmd.Flags().GetString("dataset-db")
			storeRoot, _ := cmd.Flags().GetString("store-root")
			if storeRoot == "" {
				storeRoot = os.Getenv("PACKFS_STORE_ROOT")
			}
			if datasetDB == "" && storeRoot == "" {
				datasetDB = "./dataset.db"
			}
			shardRoot, _ := cmd.Flags().GetString("shard-root")
			shardObjectRoot, _ := cmd.Flags().GetString("shard-object-root")
			groupRegex, _ := cmd.Flags().GetString("group-regex")
			groupIndex, _ := cmd.Flags().GetInt("group-index")
			groupSize, _ := cmd.Flags().GetInt("group-size")
			planFile, _ := cmd.Flags().GetString("plan-file")
			ioMode, _ := cmd.Flags().GetString("io-mode")

			ctx := context.Background()
			pool, err := db.OpenOptionalPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			if pool != nil {
				defer pool.Close()
			}
			result, err := datasetops.Create(ctx, datasetops.CreateOptions{
				RootDir:       rootDir,
				Name:          name,
				DatasetDB:     datasetDB,
				StoreRoot:     storeRoot,
				TargetRoot:    shardRoot,
				ObjectRoot:    shardObjectRoot,
				Format:        format,
				Compress:      compress,
				ShardMaxBytes: shardMaxBytes,
				GroupRegex:    groupRegex,
				GroupIndex:    groupIndex,
				GroupSize:     groupSize,
				PlanFile:      planFile,
				IOMode:        ioMode,
				Pool:          pool,
			})
			if err != nil {
				return err
			}

			fmt.Fprintf(os.Stderr, "created dataset %s (%d planned shards)\n",
				result.Dataset.Name, result.ShardCount)
			return writeCreateResult(result.Dataset, result.SQLitePath, result.ShardCount)
		},
	}
	cmd.Flags().String("root-dir", "", "root directory to scan recursively")
	cmd.Flags().String("name", "", "dataset name (default: last component of root-dir)")
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db or $PACKFS_STORE_ROOT/datasets/<dataset_key>/dataset.db)")
	cmd.Flags().String("store-root", "", "store root for fixed-directory layout (default $PACKFS_STORE_ROOT)")
	cmd.Flags().String("shard-root", "", "output root for DATA shards (default <dataset_dir>/shard)")
	cmd.Flags().String("shard-object-root", "", "optional canonical object-storage root for DATA shards")
	cmd.Flags().String("format", "bin", "shard format: bin / tar / iso")
	cmd.Flags().String("compress", "", "compression: zstd / xz / segment:zstd / segment:xz")
	cmd.Flags().Int64("shard-max-bytes", 0, "max shard size in bytes (required)")
	cmd.Flags().String("group-regex", "", "regex grouping files into shards (e.g. ch([0-9]+))")
	cmd.Flags().Int("group-index", 1, "capture group index used as group key")
	cmd.Flags().Int("group-size", 0, "max files per shard within a group (0=unlimited)")
	cmd.Flags().String("plan-file", "", "optional app-generated shard plan (TSV)")
	cmd.Flags().String("io-mode", "", "stream (default, no source checksum) or legacy (compute source checksum)")
	return cmd
}

func writeCreateResult(ds *dataset.Dataset, sqlitePath string, shardCount int) error {
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"dataset_uid":  ds.UID,
		"sqlite_path":  sqlitePath,
		"shard_count":  shardCount,
		"dataset_name": ds.Name,
	})
}
