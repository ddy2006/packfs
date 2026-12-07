package db

import (
	"context"
	"encoding/json"
	"os"

	dbstore "github.com/ddy2006/packfs/internal/db"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func migrateCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Apply pending PostgreSQL schema migrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			pool, err := dbstore.OpenPostgres(ctx)
			if err != nil {
				return errors.WrapE(err, "open postgres")
			}
			defer pool.Close()

			if err := dbstore.InitPostgresSchema(ctx, pool); err != nil {
				return errors.WrapE(err, "migrate postgres schema")
			}
			version, err := dbstore.PostgresSchemaVersion(ctx, pool)
			if err != nil {
				return err
			}
			return json.NewEncoder(os.Stdout).Encode(map[string]int{
				"schema_version": version,
			})
		},
	}
	return cmd
}
