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

func listShardsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list-shards",
		Short: "List dataset shards and build states",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			state, _ := cmd.Flags().GetString("state")
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			shards, err := datasetops.ListShards(context.Background(), absDB, state)
			if err != nil {
				return err
			}
			out := make([]map[string]any, 0, len(shards))
			for _, sh := range shards {
				out = append(out, map[string]any{
					"seq":          sh.Seq,
					"logical_path": sh.FilePath,
					"state":        sh.State,
					"file_size":    sh.FileSize,
					"sha256":       sh.Checksum,
				})
			}
			return json.NewEncoder(os.Stdout).Encode(out)
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().String("state", "", "filter: planned / packing / packed / failed")
	return cmd
}
