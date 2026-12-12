package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardverify"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

type verifyIssue struct {
	LogicalPath string `json:"logical_path"`
	Type        string `json:"type,omitempty"`
	Pos         int    `json:"pos,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Path        string `json:"path,omitempty"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

func verifyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Verify shard replicas without updating metadata",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := context.Background()
			arcsetID, _ := cmd.Flags().GetInt64("arcset-id")
			dsDB, _ := cmd.Flags().GetString("dataset-db")
			checksum, _ := cmd.Flags().GetBool("checksum")

			filter := location.Filter{
				DatasetSeq: intFlag(cmd, "dataset-seq"),
				GroupNo:    intFlag(cmd, "group"),
				StripeSeq:  intFlag(cmd, "stripe-seq"),
				Pos:        intFlag(cmd, "pos"),
			}
			var shards []location.ShardPath
			var err error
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

			issues := make([]verifyIssue, 0)
			failedShards := 0
			for _, sh := range shards {
				res := shardverify.Check(sh, checksum)
				if !res.OK {
					failedShards++
				}
				for _, replica := range res.Failures() {
					issues = append(issues, verifyIssue{
						LogicalPath: sh.LogicalPath, Type: sh.Type, Pos: sh.Pos,
						Kind: replica.Kind, Path: replica.Path,
						Status: replica.Status, Detail: replica.Detail,
					})
				}
			}
			report := map[string]any{
				"ok": failedShards == 0, "shards": len(shards),
				"failed_shards": failedShards, "issues": issues,
			}
			if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
				return err
			}
			if failedShards > 0 {
				return fmt.Errorf("%d shard(s) failed verification", failedShards)
			}
			return nil
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID (use PG instead of dataset SQLite)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().Int("group", -1, "filter by group number (arcset scope)")
	cmd.Flags().Int("stripe-seq", -1, "filter by stripe sequence (arcset scope)")
	cmd.Flags().Int("pos", -1, "filter by position (arcset scope)")
	cmd.Flags().Bool("checksum", false, "recompute BLAKE3 checksums for DATA/EC shards")
	cmd.Flags().Bool("json", true, "output JSON")
	return cmd
}
