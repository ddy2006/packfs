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

func completeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "complete",
		Short: "Check arcset placement metadata and mark it completed",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			result, err := arcsetops.Complete(ctx, pool, id)
			if err != nil {
				return errors.WrapE(err, "arcset complete")
			}
			return json.NewEncoder(os.Stdout).Encode(result)
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	return cmd
}
