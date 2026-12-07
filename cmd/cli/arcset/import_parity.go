package arcset

import (
	"context"
	"encoding/json"
	"os"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func importParityCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import-parity",
		Short: "Import EC/PAD metadata into an arcset",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			metadataDir, _ := cmd.Flags().GetString("metadata-dir")
			if metadataDir == "" {
				return errors.NewUsage("--metadata-dir is required")
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			n, err := arcsetops.ImportParity(ctx, pool, id, metadataDir)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"imported": n})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("metadata-dir", "", "directory containing shards.tsv and replicas.tsv")
	return cmd
}
