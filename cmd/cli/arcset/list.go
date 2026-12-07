package arcset

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func listCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List arcsets",
		RunE: func(cmd *cobra.Command, args []string) error {
			status, _ := cmd.Flags().GetString("status")
			ctx := context.Background()
			pool, err := db.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()
			store := arcset.NewPGStore(pool)

			arcsets, err := store.List(ctx, status)
			if err != nil {
				return errors.WrapE(err, "list arcsets")
			}
			fmt.Println(strings.Join([]string{"ID", "Name", "Status", "Phase", "Health", "Path"}, "\t"))
			for _, a := range arcsets {
				fmt.Fprintf(os.Stdout, "%d\t%s\t%s\t%s\t%s\t%s\n",
					a.ID, a.Name, a.Status, a.BuildPhase, a.Health, a.CurrentPath)
			}
			fmt.Printf("(%d arcsets)\n", len(arcsets))
			return nil
		},
	}
	cmd.Flags().String("status", "", "filter by status")
	return cmd
}
