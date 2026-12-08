package dataset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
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
			datasetDB, _ := cmd.Flags().GetString("dataset-db")
			storeRoot, _ := cmd.Flags().GetString("store-root")
			if storeRoot == "" {
				storeRoot = os.Getenv("PACKFS_STORE_ROOT")
			}
			if datasetDB == "" && storeRoot == "" {
				datasetDB = "./dataset.db"
			}
			shardRoot, _ := cmd.Flags().GetString("shard-root")
			sortRegex, _ := cmd.Flags().GetString("shard-sort-regex")
			sortIndex, _ := cmd.Flags().GetString("shard-sort-index")
			groupRegex, _ := cmd.Flags().GetString("group-regex")
			groupIndex, _ := cmd.Flags().GetInt("group-index")
			groupSize, _ := cmd.Flags().GetInt("group-size")
			planFile, _ := cmd.Flags().GetString("plan-file")
			ioMode, _ := cmd.Flags().GetString("io-mode")

			result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
				RootDir:        rootDir,
				Name:           name,
				DatasetDB:      datasetDB,
				StoreRoot:      storeRoot,
				TargetRoot:     shardRoot,
				Format:         format,
				Compress:       compress,
				ShardMaxBytes:  shardMaxBytes,
				ShardSortRegex: sortRegex,
				ShardSortIndex: sortIndex,
				GroupRegex:     groupRegex,
				GroupIndex:     groupIndex,
				GroupSize:      groupSize,
				PlanFile:       planFile,
				IOMode:         ioMode,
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
	cmd.Flags().String("format", "bin", "shard format: bin / tar / iso")
	cmd.Flags().String("compress", "", "compression: zstd / xz / segment:zstd / segment:xz")
	cmd.Flags().Int64("shard-max-bytes", 0, "max shard size in bytes (0=unlimited)")
	cmd.Flags().String("shard-sort-regex", "", "regex extracting shard sort keys")
	cmd.Flags().String("shard-sort-index", "", "comma-separated capture group indexes")
	cmd.Flags().String("group-regex", "", "regex grouping files into shards (e.g. ch([0-9]+))")
	cmd.Flags().Int("group-index", 1, "capture group index used as group key")
	cmd.Flags().Int("group-size", 0, "max files per shard within a group (0=unlimited)")
	cmd.Flags().String("plan-file", "", "optional app-generated shard plan (TSV)")
	cmd.Flags().String("io-mode", "", "stream (default, no source SHA) or legacy (compute source SHA)")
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
