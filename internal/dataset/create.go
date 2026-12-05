package dataset

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/kaichao/gopkg/errors"
	"github.com/sirupsen/logrus"
)

// CreateOptions controls dataset creation.
type CreateOptions struct {
	UID    string
	Status string
	IOMode string // stream: no source SHA; legacy: compute source SHA
}

// CreateFromDirWithOptions recursively scans a directory and creates a dataset
// with file records. It only writes the plan; shard packing is a separate step.
func CreateFromDirWithOptions(ctx context.Context, store *DatasetStore, dirPath, dsName string, opts CreateOptions) (*Dataset, error) {
	absPath, err := filepath.Abs(dirPath)
	if err != nil {
		return nil, errors.WrapE(err, "resolve absolute path", "dir", dirPath)
	}

	ioMode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return nil, err
	}
	status := opts.Status
	if status == "" {
		status = "building"
	}
	ds := &Dataset{
		UID:         opts.UID,
		Name:        dsName,
		CurrentPath: absPath,
		Status:      status,
	}
	if err := store.Create(ctx, ds); err != nil {
		return nil, err
	}

	var fileCount int
	var totalBytes int64
	var files []*File
	err = filepath.WalkDir(absPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			logrus.Warnf("skip %s: %v", path, err)
			return nil
		}
		if d.IsDir() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			logrus.Warnf("skip %s: %v", path, err)
			return nil
		}

		relPath, err := filepath.Rel(absPath, path)
		if err != nil {
			logrus.Warnf("skip %s: %v", path, err)
			return nil
		}

		var checksum string
		if ioMode.IsLegacy() {
			checksum, err = fileChecksum(path)
			if err != nil {
				logrus.Warnf("skip %s: %v", path, err)
				return nil
			}
		}

		files = append(files, &File{
			FilePath: relPath,
			FileSize: info.Size(),
			Metadata: map[string]any{
				"ctime": info.ModTime().UTC().Format(time.RFC3339),
				"mtime": info.ModTime().UTC().Format(time.RFC3339),
			},
			Checksum: checksum,
			Dataset:  ds.ID,
		})
		fileCount++
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 批量写入（比逐条 INSERT 快 10x+）
	if err := store.BatchAddFileRecords(ctx, files); err != nil {
		return nil, err
	}

	if err := store.UpdateMetadata(ctx, ds.ID, map[string]any{
		"num_files":   fileCount,
		"total_bytes": totalBytes,
	}); err != nil {
		return nil, err
	}

	logrus.Infof("created dataset %s with %d files (%d bytes) from %s", dsName, fileCount, totalBytes, absPath)
	return ds, nil
}

func fileChecksum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
