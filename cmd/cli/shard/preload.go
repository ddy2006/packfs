package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func preloadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "preload",
		Short: "Hash an existing planned DATA shard (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			if seq < 0 {
				return errors.NewUsage("--dataset-seq is required")
			}
			sourcePath, _ := cmd.Flags().GetString("source-path")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")
			chunkStr, _ := cmd.Flags().GetString("io-chunk-size")
			chunk := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --io-chunk-size: %v", err))
				}
				chunk = int(v)
			}

			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			sqlDB, err := db.OpenDatasetSQLite(absDB, true)
			if err != nil {
				return errors.WrapE(err, "open dataset sqlite", "path", absDB)
			}
			defer sqlDB.Close()

			res, err := shard.PreloadOne(context.Background(), shard.PreloadOneOptions{
				DB:            sqlDB,
				DatasetDBPath: absDB,
				Seq:           seq,
				SourcePath:    sourcePath,
				ChunkSize:     chunk,
			})
			if err != nil {
				return err
			}

			if metadataOut == "" {
				metadataOut = filepath.Join(filepath.Dir(absDB), "metadata", fmt.Sprintf("%04d", seq))
			}
			shardRec := shardmeta.ShardRecord{
				DatasetUID: res.DatasetUID, DatasetKey: res.DatasetKey,
				DatasetSeq: res.Seq, Type: "DATA", LogicalPath: res.LogicalPath,
				FileSize: res.FileSize, Checksum: res.Checksum, Segments: res.Segments,
			}
			if err := shardmeta.WriteDataset(metadataOut, shardRec, res.Replicas); err != nil {
				return err
			}

			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid":  res.DatasetUID,
				"dataset_seq":  res.Seq,
				"logical_path": res.LogicalPath,
				"source_path":  res.OutputPath,
				"file_size":    res.FileSize,
				"checksum":     res.Checksum,
				"metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().String("source-path", "", "existing shard file; must equal <shard_root>/<logical_path>")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	cmd.Flags().String("io-chunk-size", "8MiB", "streaming hash chunk size")
	return cmd
}
