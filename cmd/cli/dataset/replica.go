package dataset

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func addReplicaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add-replica",
		Short: "Register dataset shard replicas from replicas.tsv",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			if metadataDir == "" {
				return errors.NewUsage("--metadata-dir is required")
			}
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			n, err := datasetops.AddReplica(context.Background(), absDB, metadataDir)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"replicas": n})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().String("metadata-dir", "", "directory containing replicas.tsv")
	return cmd
}

func removeReplicaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "remove-replica",
		Short: "Delete dataset shard replicas by key",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			seq, _ := cmd.Flags().GetInt("dataset-seq")
			if seq < 0 {
				return errors.NewUsage("--dataset-seq is required")
			}
			kind, _ := cmd.Flags().GetString("kind")
			node, _ := cmd.Flags().GetString("node")
			root, _ := cmd.Flags().GetString("root")
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			n, err := datasetops.RemoveReplica(context.Background(), absDB, seq, kind, node, root)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"removed": n})
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().String("kind", "", "replica kind filter")
	cmd.Flags().String("node", "", "node IP filter")
	cmd.Flags().String("root", "", "root filter")
	return cmd
}
