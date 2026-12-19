package fuse

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/hanwen/go-fuse/v2/fuse"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ArcsetMountOptions selects an arcset mount.
type ArcsetMountOptions struct {
	ArcsetID     int64
	DatasetDBDir string // optional override for t_dataset_ref.sqlite_path
}

// BuildArcsetIndex builds a virtual index from PG placement plus each
// dataset SQLite. The virtual tree root contains one directory per dataset_key.
func BuildArcsetIndex(ctx context.Context, pool *pgxpool.Pool, opts ArcsetMountOptions) (*Index, error) {
	arcsetID := opts.ArcsetID
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	if !filepath.IsAbs(a.CurrentPath) {
		return nil, fmt.Errorf("arcset current_path must be absolute: %q", a.CurrentPath)
	}
	format, _ := a.Metadata["format"].(string)
	if format != "" {
		if err := ValidateFormatForMount(format); err != nil {
			return nil, err
		}
	}
	compress, _ := a.Metadata["compress"].(string)
	if err := ValidateCompress(compress); err != nil {
		return nil, err
	}
	relations, err := store.ListRelations(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	dataFile := map[string]string{}
	resolved, err := location.ResolveArcset(ctx, pool, arcsetID, location.Filter{Type: "DATA"})
	if err != nil {
		return nil, err
	}
	for _, sh := range resolved {
		key := fmt.Sprintf("%d/%d", sh.DatasetRef, sh.DatasetSeq)
		for _, r := range sh.Replicas {
			if r.Available {
				dataFile[key] = r.Path
				break
			}
		}
	}

	idx := &Index{Files: map[string][]SegmentLoc{}, Format: format, Compress: compress}
	for _, rel := range relations {
		sqlitePath := rel.SQLitePath
		if opts.DatasetDBDir != "" {
			perUID := dataset.DBPath(opts.DatasetDBDir, rel.UID)
			perKey := filepath.Join(opts.DatasetDBDir, dataset.DiscoveredDatasetKey(rel.UID), "dataset.db")
			switch {
			case fileExists(perUID):
				sqlitePath = perUID
			case fileExists(perKey):
				sqlitePath = perKey
			case fileExists(filepath.Join(opts.DatasetDBDir, "dataset.db")):
				sqlitePath = filepath.Join(opts.DatasetDBDir, "dataset.db")
			default:
				sqlitePath = perUID
			}
		}
		dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
		if err != nil {
			return nil, fmt.Errorf("open dataset %s (%s): %w", rel.UID, sqlitePath, err)
		}
		ds, err := findDataset(ctx, dsDB)
		if err != nil {
			dsDB.Close()
			return nil, fmt.Errorf("find dataset %s: %w", rel.UID, err)
		}
		if idx.Format == "" {
			idx.Format, _ = ds.Metadata["format"].(string)
			if idx.Format == "" {
				idx.Format = "bin"
			}
			if err := ValidateFormatForMount(idx.Format); err != nil {
				dsDB.Close()
				return nil, err
			}
		}
		if idx.Compress == "" {
			idx.Compress, _ = ds.Metadata["compress"].(string)
			if err := ValidateCompress(idx.Compress); err != nil {
				dsDB.Close()
				return nil, err
			}
		}
		dsRoot, _ := ds.Metadata["shard_root"].(string)
		if dsRoot == "" {
			dsRoot = filepath.Join(filepath.Dir(sqlitePath), "shard")
		}
		// Keep the canonical root fallback aligned with location.ResolveDataset.
		rows, err := dsDB.QueryContext(ctx, `
			SELECT f.file_path, f.file_size, COALESCE(seg.offset,0),
			       COALESCE(seg.size,0), COALESCE(seg.csize,0),
			       COALESCE(seg.file_offset,0), s.seq, s.logical_path
			FROM t_file f
			JOIN t_segment seg ON seg.file = f.id
			JOIN t_shard s ON s.id = seg.shard
			WHERE f.dataset = ?
			ORDER BY f.file_path, COALESCE(seg.file_offset,0), seg.id`, ds.ID)
		if err != nil {
			dsDB.Close()
			return nil, fmt.Errorf("query dataset %s: %w", rel.UID, err)
		}
		for rows.Next() {
			var fp, dsLogicalPath string
			var fileSize, offset, size, csize, fileOffset int64
			var seq int
			if err := rows.Scan(&fp, &fileSize, &offset, &size, &csize, &fileOffset, &seq, &dsLogicalPath); err != nil {
				rows.Close()
				dsDB.Close()
				return nil, err
			}
			if err := ValidateVirtualPath(fp); err != nil {
				rows.Close()
				dsDB.Close()
				return nil, err
			}
			key := fmt.Sprintf("%d/%d", rel.DatasetRef, seq)
			shardPath := dataFile[key]
			if shardPath == "" {
				shardPath = filepath.Join(dsRoot, dsLogicalPath)
			}
			virtual := filepath.ToSlash(filepath.Join(rel.DatasetKey, fp))
			idx.Files[virtual] = append(idx.Files[virtual], SegmentLoc{
				DatasetUID: rel.UID,
				ShardPath:  shardPath,
				Offset:     offset,
				Size:       size,
				Csize:      csize,
				FileOffset: fileOffset,
				FileSize:   fileSize,
			})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			dsDB.Close()
			return nil, err
		}
		rows.Close()
		dsDB.Close()
	}
	if idx.Format == "" {
		idx.Format = "bin"
	}
	return idx, nil
}

func findDataset(ctx context.Context, db *sql.DB) (*dataset.Dataset, error) {
	store := dataset.NewDatasetStore(db)
	limit := 1
	all, err := store.Find(ctx, dataset.Filter{Limit: &limit})
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("dataset sqlite has no dataset")
	}
	return all[0], nil
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

// MountArcset mounts an arcset read-only. Root children are dataset_key dirs.
func MountArcset(ctx context.Context, pool *pgxpool.Pool, opts ArcsetMountOptions,
	mountPoint, fsName string) (*fuse.Server, error) {
	idx, err := BuildArcsetIndex(ctx, pool, opts)
	if err != nil {
		return nil, err
	}
	if len(idx.Files) == 0 {
		return nil, fmt.Errorf("no files found for arcset %d", opts.ArcsetID)
	}
	return MountIndex(idx, mountPoint, fsName)
}
