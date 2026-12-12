package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func pathCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "path",
		Short: "Resolve logical shards to physical replica paths",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			arcsetID, _ := cmd.Flags().GetInt64("arcset-id")
			dsDB, _ := cmd.Flags().GetString("dataset-db")
			asTSV, _ := cmd.Flags().GetBool("tsv")
			requireAvailable, _ := cmd.Flags().GetBool("require-available")

			filter := location.Filter{
				DatasetSeq: intFlag(cmd, "dataset-seq"),
				Partition:  intFlag(cmd, "partition"),
				GroupNo:    intFlag(cmd, "group"),
				StripeSeq:  intFlag(cmd, "stripe-seq"),
				Pos:        intFlag(cmd, "pos"),
			}

			var (
				shards []location.ShardPath
				err    error
			)
			if arcsetID > 0 {
				pool, e := db.OpenPostgres(ctx)
				if e != nil {
					return errors.WrapE(e, "open postgres")
				}
				defer pool.Close()
				shards, err = location.ResolveArcset(ctx, pool, arcsetID, filter)
			} else {
				if dsDB == "" {
					dsDB = "./dataset.db"
				}
				absDB, e := filepath.Abs(dsDB)
				if e != nil {
					return errors.WrapE(e, "resolve dataset sqlite path")
				}
				pool := openOptionalPG(ctx)
				if pool != nil {
					defer pool.Close()
				}
				shards, err = location.ResolveDataset(ctx, absDB, filter, pool)
			}
			if err != nil {
				return err
			}
			if requireAvailable {
				for _, sh := range shards {
					if !sh.Available() {
						return fmt.Errorf("shard %s has no available replica", sh.LogicalPath)
					}
				}
			}
			if asTSV {
				return writePathTSV(shards)
			}
			return json.NewEncoder(os.Stdout).Encode(shards)
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID (use PG instead of dataset SQLite)")
	cmd.Flags().Int("dataset-seq", -1, "filter by dataset-local shard seq")
	cmd.Flags().Int("partition", -1, "filter by partition")
	cmd.Flags().Int("group", -1, "filter by group_no")
	cmd.Flags().Int("stripe-seq", -1, "filter by stripe_seq")
	cmd.Flags().Int("pos", -1, "filter by position")
	cmd.Flags().Bool("json", false, "output JSON (default)")
	cmd.Flags().Bool("tsv", false, "output TSV")
	cmd.Flags().Bool("require-available", false, "fail when any shard has no available replica")
	return cmd
}

func intFlag(cmd *cobra.Command, name string) *int {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	v, _ := cmd.Flags().GetInt(name)
	return &v
}

func openOptionalPG(ctx context.Context) *pgxpool.Pool {
	pool, err := db.OpenPostgres(ctx)
	if err != nil {
		return nil
	}
	return pool
}

func writePathTSV(shards []location.ShardPath) error {
	fmt.Fprintln(os.Stdout, "logical_path\ttype\tsize\tchecksum\tkind\tnode_ip\troot\trel_path\tstate\tpriority\tavailable\tpath")
	for _, sh := range shards {
		for _, r := range sh.Replicas {
			fmt.Fprintf(os.Stdout, "%s\t%s\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%t\t%s\n",
				sh.LogicalPath, sh.Type, sh.FileSize, sh.Checksum, r.Kind, r.NodeIP,
				r.Root, r.RelPath, r.State, r.Priority, r.Available, r.Path)
		}
		if len(sh.Replicas) == 0 {
			fmt.Fprintf(os.Stdout, "%s\t%s\t%d\t%s\t\t\t\t\t\t0\tfalse\t\n",
				sh.LogicalPath, sh.Type, sh.FileSize, sh.Checksum)
		}
	}
	return nil
}
