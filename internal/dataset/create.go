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

// ScanResult is the file inventory produced before a dataset row is written.
type ScanResult struct {
	Root       string
	Files      []*File
	TotalBytes int64
}

// ScanDir recursively scans a directory without writing a dataset.
func ScanDir(dirPath, ioMode string) (*ScanResult, error) {
	absPath, err := filepath.Abs(dirPath)
	if err != nil {
		return nil, errors.WrapE(err, "resolve absolute path", "dir", dirPath)
	}
	mode, err := shardio.ResolveMode(ioMode)
	if err != nil {
		return nil, err
	}

	var files []*File
	var totalBytes int64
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
		if mode.IsLegacy() {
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
		})
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &ScanResult{Root: absPath, Files: files, TotalBytes: totalBytes}, nil
}

// CreateFromDirWithOptions recursively scans a directory and creates a dataset
// with file records. It only writes the dataset; shard packing is separate.
func CreateFromDirWithOptions(ctx context.Context, store *DatasetStore, dirPath, dsName string, opts CreateOptions) (*Dataset, error) {
	scan, err := ScanDir(dirPath, opts.IOMode)
	if err != nil {
		return nil, err
	}
	return CreateFromScan(ctx, store, scan, dsName, opts)
}

// CreateFromScan writes a dataset and its file records from a pre-scanned
// directory. It allows callers to validate a custom plan before creating the
// dataset.
func CreateFromScan(ctx context.Context, store *DatasetStore, scan *ScanResult, dsName string, opts CreateOptions) (*Dataset, error) {
	if scan == nil {
		return nil, errors.E("scan result is required")
	}
	status := opts.Status
	if status == "" {
		status = "building"
	}
	ds := &Dataset{
		UID:         opts.UID,
		Name:        dsName,
		CurrentPath: scan.Root,
		Status:      status,
	}
	if err := store.Create(ctx, ds); err != nil {
		return nil, err
	}

	for _, f := range scan.Files {
		f.Dataset = ds.ID
	}
	// 批量写入（比逐条 INSERT 快 10x+）
	if err := store.BatchAddFileRecords(ctx, scan.Files); err != nil {
		return nil, err
	}

	if err := store.UpdateMetadata(ctx, ds.ID, map[string]any{
		"num_files":   len(scan.Files),
		"total_bytes": scan.TotalBytes,
	}); err != nil {
		return nil, err
	}

	logrus.Infof("created dataset %s with %d files (%d bytes) from %s",
		dsName, len(scan.Files), scan.TotalBytes, scan.Root)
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
