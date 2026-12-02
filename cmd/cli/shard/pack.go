package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func packCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pack",
		Short: "Pack one planned DATA shard (data plane)",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			if seq < 0 {
				return errors.NewUsage("--dataset-seq is required")
			}
			outputDir, _ := cmd.Flags().GetString("output-dir")
			metadataOut, _ := cmd.Flags().GetString("metadata-out")

			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			sqlDB, err := db.OpenDatasetSQLite(absDB, true)
			if err != nil {
				return errors.WrapE(err, "open dataset sqlite", "path", absDB)
			}
			defer sqlDB.Close()

			res, err := shard.PackOne(context.Background(), shard.PackOneOptions{
				DB:            sqlDB,
				DatasetDBPath: absDB,
				Seq:           seq,
				OutputDir:     outputDir,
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
				FileSize: res.FileSize, SHA256: res.SHA256, Segments: res.Segments,
			}
			if err := shardmeta.WriteDataset(metadataOut, shardRec, res.Replicas); err != nil {
				return err
			}

			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"dataset_uid":  res.DatasetUID,
				"dataset_seq":  res.Seq,
				"logical_path": res.LogicalPath,
				"output_path":  res.OutputPath,
				"file_size":    res.FileSize,
				"sha256":       res.SHA256,
				"metadata_out": metadataOut,
			})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().String("output-dir", "", "override shard output directory")
	cmd.Flags().String("metadata-out", "", "directory for shards.tsv/replicas.tsv")
	return cmd
}
