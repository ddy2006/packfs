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

func releaseDiskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release-disk",
		Short: "Release verified disk replicas of arcset shards",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			opts := arcsetops.ReleaseDiskOptions{}
			if cmd.Flags().Changed("partition") {
				partition, _ := cmd.Flags().GetInt("partition")
				if partition < 0 {
					return errors.NewUsage("--partition must be non-negative")
				}
				opts.Partition = &partition
			}
			opts.Kind, _ = cmd.Flags().GetString("kind")
			opts.DryRun, _ = cmd.Flags().GetBool("dry-run")

			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			result, err := arcsetops.ReleaseDisk(ctx, pool, id, opts)
			if err != nil {
				return errors.WrapE(err, "release disk replicas")
			}
			return json.NewEncoder(os.Stdout).Encode(result)
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().Int("partition", -1, "partition filter (default all)")
	cmd.Flags().String("kind", "", "replica kind filter (global or node)")
	cmd.Flags().Bool("dry-run", false, "report what would be deleted without deleting")
	return cmd
}
