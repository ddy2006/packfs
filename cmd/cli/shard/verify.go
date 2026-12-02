package shard

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

type verifyIssue struct {
	LogicalPath string `json:"logical_path"`
	Kind        string `json:"kind"`
	Detail      string `json:"detail"`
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

			filter := location.Filter{DatasetSeq: intFlag(cmd, "dataset-seq")}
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
				shards, err = location.ResolveDataset(ctx, absDB, filter, nil)
			}
			if err != nil {
				return err
			}

			issues := make([]verifyIssue, 0)
			for _, sh := range shards {
				path := ""
				for _, r := range sh.Replicas {
					if r.Available {
						path = r.Path
						break
					}
				}
				if path == "" {
					issues = append(issues, verifyIssue{sh.LogicalPath, "missing_shard", "no available replica"})
					continue
				}
				if checksum && sh.SHA256 != "" {
					sum, err := ec.SHA256File(path)
					if err != nil {
						issues = append(issues, verifyIssue{sh.LogicalPath, "checksum", err.Error()})
					} else if sum != sh.SHA256 {
						issues = append(issues, verifyIssue{sh.LogicalPath, "checksum", "sha256 mismatch"})
					}
				}
			}
			report := map[string]any{
				"ok": len(issues) == 0, "shards": len(shards), "issues": issues,
			}
			if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
				return err
			}
			if len(issues) > 0 {
				return fmt.Errorf("%d verification issue(s)", len(issues))
			}
			return nil
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID (use PG instead of dataset SQLite)")
	cmd.Flags().Int("dataset-seq", -1, "dataset-local shard seq")
	cmd.Flags().Bool("checksum", false, "recompute SHA-256")
	cmd.Flags().Bool("ec", false, "also verify EC stripes (reserved)")
	cmd.Flags().Bool("json", true, "output JSON")
	return cmd
}
