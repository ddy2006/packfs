package dataset

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/fsops"
	pfuse "github.com/ddy2006/packfs/internal/fuse"
	"github.com/kaichao/gopkg/errors"
	"github.com/spf13/cobra"
)

func readFileCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "read-file",
		Short: "Read one file from a dataset",
		RunE: func(cmd *cobra.Command, args []string) error {
			dbPath, _ := cmd.Flags().GetString("dataset-db")
			if dbPath == "" {
				dbPath = "./dataset.db"
			}
			filePath, _ := cmd.Flags().GetString("file-path")
			if filePath == "" {
				return errors.NewUsage("--file-path is required")
			}
			outputPath, _ := cmd.Flags().GetString("output")
			absDB, err := filepath.Abs(dbPath)
			if err != nil {
				return errors.WrapE(err, "resolve dataset sqlite path")
			}
			cleanPath := filepath.Clean(filePath)
			if err := pfuse.ValidateVirtualPath(cleanPath); err != nil {
				return err
			}

			ctx := context.Background()
			mount, err := fsops.OpenDataset(ctx, "", absDB, "")
			if err != nil {
				return err
			}
			defer mount.Close()
			if _, ok := mount.Index.Files[cleanPath]; !ok {
				return fmt.Errorf("file %q not found in dataset %s", filePath, mount.Dataset.UID)
			}

			var poolCloser func()
			if pool, err := db.OpenOptionalPostgres(ctx); err == nil && pool != nil {
				poolCloser = pool.Close
				defer poolCloser()
				mount.Index.OnAccess = func(uid string) {
					if _, err := datasetreg.TouchAccess(ctx, pool, uid, time.Now()); err != nil {
						fmt.Fprintf(os.Stderr, "warning: update dataset last_access_at: %v\n", err)
					}
				}
			}

			if outputPath != "" {
				f, err := os.Create(outputPath)
				if err != nil {
					return errors.WrapE(err, "create output file", "path", outputPath)
				}
				n, readErr := mount.Index.ReadFile(f, cleanPath)
				closeErr := f.Close()
				if readErr != nil {
					os.Remove(outputPath)
					return readErr
				}
				if closeErr != nil {
					os.Remove(outputPath)
					return closeErr
				}
				_ = n
				return nil
			}
			_, err = mount.Index.ReadFile(cmd.OutOrStdout(), cleanPath)
			return err
		},
	}
	cmd.Flags().String("dataset-db", "", "path to dataset SQLite (default ./dataset.db)")
	cmd.Flags().String("file-path", "", "file path inside the dataset")
	cmd.Flags().String("output", "", "write file content to this path instead of stdout")
	return cmd
}
