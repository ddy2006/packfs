// Package fs provides CLI commands for FUSE filesystem management.
package fs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/fsck"
	"github.com/ddy2006/packfs/internal/fsops"
	pfuse "github.com/ddy2006/packfs/internal/fuse"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

// Command returns the fs parent command with all subcommands registered.
func Command() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "fs",
		Short: "Manage FUSE filesystems",
	}
	cmd.AddCommand(mountCmd())
	cmd.AddCommand(umountCmd())
	cmd.AddCommand(listCmd())
	cmd.AddCommand(fsckCmd())
	return cmd
}

func mountCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mount",
		Short: "Mount a dataset or arcset as a read-only filesystem",
		RunE: func(cmd *cobra.Command, args []string) error {
			mountPoint, _ := cmd.Flags().GetString("mount-point")
			if mountPoint == "" {
				return errors.NewUsage("--mount-point is required")
			}
			sourceRoot, _ := cmd.Flags().GetString("source-root")
			datasetDB, _ := cmd.Flags().GetString("dataset-db")
			datasetUID, _ := cmd.Flags().GetString("dataset-uid")
			arcsetID, _ := cmd.Flags().GetInt64("arcset-id")
			datasetDBDir, _ := cmd.Flags().GetString("dataset-db-dir")

			hasDatasetTarget := sourceRoot != "" || datasetDB != ""
			if hasDatasetTarget && arcsetID != 0 {
				return errors.NewUsage("--arcset-id cannot be combined with --source-root or --dataset-db")
			}
			if arcsetID == 0 && !hasDatasetTarget {
				return errors.NewUsage("one of --arcset-id, --source-root, or --dataset-db is required")
			}
			if sourceRoot != "" && datasetDB != "" {
				return errors.NewUsage("--source-root and --dataset-db are mutually exclusive")
			}
			if datasetUID != "" && sourceRoot == "" && datasetDB == "" {
				return errors.NewUsage("--dataset-uid requires --source-root")
			}

			absMount, err := filepath.Abs(mountPoint)
			if err != nil {
				return errors.WrapE(err, "resolve mount point")
			}
			if err := prepareMountPoint(absMount); err != nil {
				return err
			}

			ctx := context.Background()
			var (
				index  *pfuse.Index
				fsName string
				close  func() error
			)
			if arcsetID != 0 {
				pool, err := db.OpenPostgres(ctx)
				if err != nil {
					return errors.WrapE(err, "open postgres")
				}
				defer pool.Close()
				m, err := fsops.OpenArcset(ctx, pool, arcsetID, datasetDBDir)
				if err != nil {
					return err
				}
				index, fsName = m.Index, m.FsName
				index.OnAccess = func(uid string) {
					if _, err := datasetreg.TouchAccess(ctx, pool, uid, time.Now()); err != nil {
						fmt.Fprintf(os.Stderr, "warning: update dataset last_access_at: %v\n", err)
					}
				}
				close = func() error { return nil }
			} else {
				var pool *pgxpool.Pool
				if p, err := db.OpenOptionalPostgres(ctx); err != nil {
					fmt.Fprintf(os.Stderr, "warning: postgres unavailable for access tracking: %v\n", err)
				} else if p != nil {
					pool = p
					defer pool.Close()
				}
				m, err := fsops.OpenDataset(ctx, sourceRoot, datasetDB, datasetUID)
				if err != nil {
					return err
				}
				index, fsName = m.Index, m.FsName
				if pool != nil {
					sqlitePath := m.SQLitePath
					index.OnAccess = func(_ string) {
						if _, err := datasetreg.TouchAccessForSQLite(ctx, pool, sqlitePath, time.Now()); err != nil {
							fmt.Fprintf(os.Stderr, "warning: update dataset last_access_at: %v\n", err)
						}
					}
				}
				close = m.Close
			}
			defer close()

			server, err := pfuse.MountIndex(index, absMount, fsName)
			if err != nil {
				return errors.WrapE(err, "mount FUSE")
			}
			sigCh := make(chan os.Signal, 1)
			signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
			go func() {
				<-sigCh
				server.Unmount()
			}()
			server.Wait()
			fmt.Fprintf(os.Stderr, "Unmounted.\n")
			return nil
		},
	}
	cmd.Flags().String("source-root", "", "directory containing flat *.db or <dataset_key>/dataset.db")
	cmd.Flags().String("dataset-db", "", "dataset SQLite to mount")
	cmd.Flags().String("dataset-uid", "", "dataset UID when --source-root has multiple datasets")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID to mount")
	cmd.Flags().String("dataset-db-dir", "", "override directory for dataset SQLite files (flat or fixed layout)")
	cmd.Flags().String("mount-point", "", "mount point directory")
	return cmd
}

func prepareMountPoint(path string) error {
	if mounted, err := fsops.IsMounted(path); err == nil && mounted {
		return errors.E("mount point is already a packfs mount", "mount_point", path)
	}
	if err := os.MkdirAll(path, 0755); err != nil {
		return errors.WrapE(err, "create mount point")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return errors.WrapE(err, "read mount point")
	}
	if len(entries) > 0 {
		return errors.E("mount point must be empty", "mount_point", path)
	}
	return nil
}

func umountCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "umount",
		Short: "Unmount a packfs filesystem",
		RunE: func(cmd *cobra.Command, args []string) error {
			mountPoint, _ := cmd.Flags().GetString("mount-point")
			if mountPoint == "" {
				return errors.NewUsage("--mount-point is required")
			}
			abs, err := filepath.Abs(mountPoint)
			if err != nil {
				return err
			}
			if err := fsops.Unmount(abs); err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().String("mount-point", "", "mount point directory")
	return cmd
}

func listCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List local packfs mounts",
		RunE: func(cmd *cobra.Command, args []string) error {
			mounts, err := fsops.ListMounts()
			if err != nil {
				return err
			}
			jsonOut, _ := cmd.Flags().GetBool("json")
			if jsonOut {
				return json.NewEncoder(os.Stdout).Encode(mounts)
			}
			for _, m := range mounts {
				fmt.Printf("%s\t%s\t%s\n", m.MountPoint, m.Type, m.Target)
			}
			return nil
		},
	}
	cmd.Flags().Bool("json", false, "output JSON")
	return cmd
}

func fsckCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "fsck",
		Short: "Check filesystem integrity (read-only)",
		RunE: func(cmd *cobra.Command, args []string) error {
			datasetDB, _ := cmd.Flags().GetString("dataset-db")
			arcsetID, _ := cmd.Flags().GetInt64("arcset-id")
			checksum, _ := cmd.Flags().GetBool("checksum")
			verifyEC, _ := cmd.Flags().GetBool("ec")
			datasetDBDir, _ := cmd.Flags().GetString("dataset-db-dir")
			jsonOut, _ := cmd.Flags().GetBool("json")
			if (datasetDB == "") == (arcsetID == 0) {
				return errors.NewUsage("exactly one of --dataset-db or --arcset-id is required")
			}

			ctx := context.Background()
			opts := fsck.Options{Checksum: checksum, EC: verifyEC, DatasetDBDir: datasetDBDir}
			var (
				report *fsck.Report
				err    error
			)
			if datasetDB != "" {
				abs, absErr := filepath.Abs(datasetDB)
				if absErr != nil {
					return absErr
				}
				report, err = fsck.CheckDataset(ctx, abs, opts)
			} else {
				pool, poolErr := db.OpenPostgres(ctx)
				if poolErr != nil {
					return errors.WrapE(poolErr, "open postgres")
				}
				defer pool.Close()
				report, err = fsck.CheckArcset(ctx, pool, arcsetID, opts)
			}
			if err != nil {
				return err
			}
			if jsonOut {
				if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
					return err
				}
			} else {
				printReport(report)
			}
			if !report.OK {
				return errors.E("fsck found issues", "target", report.Target, "issues", len(report.Issues))
			}
			return nil
		},
	}
	cmd.Flags().String("dataset-db", "", "dataset SQLite to check")
	cmd.Flags().Int64("arcset-id", 0, "arcset ID to check")
	cmd.Flags().String("dataset-db-dir", "", "override directory for dataset SQLite files (flat or fixed layout)")
	cmd.Flags().Bool("checksum", false, "verify shard BLAKE3 checksum")
	cmd.Flags().Bool("ec", false, "verify EC stripes")
	cmd.Flags().Bool("json", false, "output JSON")
	return cmd
}

func printReport(report *fsck.Report) {
	fmt.Printf("target: %s\n", report.Target)
	fmt.Printf("shards: %d, files: %d, issues: %d\n", report.Shards, report.Files, len(report.Issues))
	for _, issue := range report.Issues {
		if issue.Path != "" {
			fmt.Printf("  [%s] %s: %s\n", issue.Kind, issue.Path, issue.Detail)
		} else {
			fmt.Printf("  [%s] %s\n", issue.Kind, issue.Detail)
		}
	}
}
