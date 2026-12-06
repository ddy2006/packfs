package arcset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/validate"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func validateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate arcset DATA and EC shards",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			stage, _ := cmd.Flags().GetString("stage")
			chunkStr, _ := cmd.Flags().GetString("ec-chunk-size")
			chunkSize := 0
			if chunkStr != "" {
				v, err := arcsetops.ParseBytes(chunkStr)
				if err != nil {
					return errors.NewUsage(fmt.Sprintf("invalid --ec-chunk-size: %v", err))
				}
				chunkSize = int(v)
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			if err := validate.Run(ctx, pool, validate.Options{
				ArcsetID: id, Stage: stage, ChunkSize: chunkSize,
			}); err != nil {
				return errors.WrapE(err, "validate")
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]any{"status": "ok", "stage": stage})
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().String("stage", "all", "validate stage: data | ec | all")
	cmd.Flags().String("ec-chunk-size", "8MiB", "validate chunk size")
	return cmd
}
