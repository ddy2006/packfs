// Package fsops implements filesystem mount preparation, local mount-table
// inspection, and shared checks for the CLI and HTTP API.
package fsops

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	pfuse "github.com/ddy2006/packfs/internal/fuse"
	"github.com/ddy2006/packfs/internal/shard"
)

// DatasetMount is a prepared read-only dataset mount.
type DatasetMount struct {
	SQLitePath string
	Dataset    *dataset.Dataset
	Index      *pfuse.Index
	FsName     string
	DB         *sql.DB
}

func (m *DatasetMount) Close() error {
	if m == nil || m.DB == nil {
		return nil
	}
	return m.DB.Close()
}

// ResolveDatasetDB finds the dataset SQLite from --dataset-db or a source
// directory containing *.db. If multiple databases exist, datasetUID is
// required to disambiguate.
func ResolveDatasetDB(sourceRoot, datasetDB, datasetUID string) (string, error) {
	if datasetDB != "" {
		abs, err := filepath.Abs(datasetDB)
		if err != nil {
			return "", fmt.Errorf("resolve dataset sqlite: %w", err)
		}
		if info, err := os.Stat(abs); err != nil || info.IsDir() {
			if err == nil {
				err = fmt.Errorf("is a directory")
			}
			return "", fmt.Errorf("dataset sqlite %s: %w", abs, err)
		}
		return abs, nil
	}
	if sourceRoot == "" {
		return "", fmt.Errorf("one of --source-root or --dataset-db is required")
	}
	root, err := filepath.Abs(sourceRoot)
	if err != nil {
		return "", fmt.Errorf("resolve source root: %w", err)
	}
	if datasetUID != "" {
		if err := dataset.ValidateUID(datasetUID); err != nil {
			return "", err
		}
		path := dataset.DBPath(root, datasetUID)
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			return "", fmt.Errorf("dataset sqlite not found: %s", path)
		}
		return path, nil
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return "", fmt.Errorf("read source root %s: %w", root, err)
	}
	var paths []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".db") {
			continue
		}
		paths = append(paths, filepath.Join(root, entry.Name()))
	}
	sort.Strings(paths)
	switch len(paths) {
	case 0:
		return "", fmt.Errorf("no *.db found under %s", root)
	case 1:
		return paths[0], nil
	default:
		return "", fmt.Errorf("multiple *.db found under %s; specify --dataset-uid or --dataset-db", root)
	}
}

// OpenDataset prepares a dataset for read-only FUSE mounting. It verifies that
// the dataset is built and all DATA shards are present in shard_root.
func OpenDataset(ctx context.Context, sourceRoot, datasetDB, datasetUID string) (*DatasetMount, error) {
	sqlitePath, err := ResolveDatasetDB(sourceRoot, datasetDB, datasetUID)
	if err != nil {
		return nil, err
	}
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	fail := func(err error) (*DatasetMount, error) {
		dsDB.Close()
		return nil, err
	}

	store := dataset.NewDatasetStore(dsDB)
	ds, err := datasetops.FindSingle(ctx, store)
	if err != nil {
		return fail(err)
	}
	if ds.Status != "built" {
		return fail(fmt.Errorf("dataset %s is not built (status=%s)", ds.UID, ds.Status))
	}

	shardRoot, _ := ds.Metadata["shard_root"].(string)
	if shardRoot == "" {
		shardRoot = ds.CurrentPath
	}
	if !filepath.IsAbs(shardRoot) {
		return fail(fmt.Errorf("dataset shard root must be absolute: %q", shardRoot))
	}
	format, _ := ds.Metadata["format"].(string)
	compress, _ := ds.Metadata["compress"].(string)

	shardStore := shard.NewDatasetStore(dsDB)
	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		return fail(fmt.Errorf("list dataset shards: %w", err))
	}
	if len(shards) == 0 {
		return fail(fmt.Errorf("dataset %s has no DATA shards", ds.UID))
	}
	for _, sh := range shards {
		if sh.FilePath == "" {
			return fail(fmt.Errorf("dataset %s has a shard with empty file path", ds.UID))
		}
		if _, err := os.Stat(filepath.Join(shardRoot, sh.FilePath)); err != nil {
			return fail(fmt.Errorf("DATA shard %s is not present under %s; dataset may be absorbed, use --arcset-id",
				sh.FilePath, shardRoot))
		}
	}

	idx, err := pfuse.BuildIndex(ctx, dsDB, pfuse.MountOptions{
		DatasetID:   ds.ID,
		DatasetRoot: shardRoot,
		Format:      format,
		Compress:    compress,
	})
	if err != nil {
		return fail(err)
	}
	return &DatasetMount{
		SQLitePath: sqlitePath,
		Dataset:    ds,
		Index:      idx,
		FsName:     "packfs:dataset:" + ds.UID,
		DB:         dsDB,
	}, nil
}
