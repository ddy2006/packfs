package arcset

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/validate"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func validateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate DATA shards of one stripe",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, _ := cmd.Flags().GetInt64("id")
			if id <= 0 {
				return errors.NewUsage("--id is required")
			}
			if !cmd.Flags().Changed("stripe-seq") {
				return errors.NewUsage("--stripe-seq is required")
			}
			group, _ := cmd.Flags().GetInt("group")
			stripeSeq, _ := cmd.Flags().GetInt("stripe-seq")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			report, err := validate.Run(ctx, pool, validate.Options{
				ArcsetID: id, Group: group, StripeSeq: stripeSeq,
			})
			if err != nil {
				return errors.WrapE(err, "validate")
			}
			if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
				return err
			}
			if report.Failed > 0 {
				return fmt.Errorf("%d DATA shard(s) failed", report.Failed)
			}
			return nil
		},
	}
	cmd.Flags().Int64("id", 0, "arcset ID")
	cmd.Flags().Int("group", 0, "group number")
	cmd.Flags().Int("stripe-seq", -1, "stripe sequence (required)")
	return cmd
}
