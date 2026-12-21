// Package datasetops implements dataset creation and lifecycle operations
// shared by the CLI and HTTP API.
package datasetops

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CreateOptions controls dataset creation.
type CreateOptions struct {
	RootDir       string
	Name          string
	DBDir         string
	DatasetDB     string // explicit SQLite path; default ./dataset.db in CLI
	StoreRoot     string // fixed-directory root; used when DatasetDB and DBDir are empty
	TargetRoot    string // shard output root (--shard-root)
	ObjectRoot    string // optional canonical object-storage root (--shard-object-root)
	Format        string
	Compress      string
	ShardMaxBytes int64
	GroupRegex    string
	GroupIndex    int
	GroupSize     int
	PlanFile      string // optional app-generated shard plan (TSV)
	IOMode        string
	Pool          *pgxpool.Pool // optional; when non-nil register dataset summary in PG
}

// CreateResult is the outcome of dataset creation.
type CreateResult struct {
	Dataset    *dataset.Dataset
	SQLitePath string
	ShardCount int
}

// Info describes one dataset found in a dataset directory.
type Info struct {
	Dataset    *dataset.Dataset
	SQLitePath string
	ShardCount int
}

// Create scans a directory, creates a dataset SQLite, and optionally builds
// DATA shards.
func Create(ctx context.Context, opts CreateOptions) (*CreateResult, error) {
	if opts.RootDir == "" {
		return nil, fmt.Errorf("root directory is required")
	}
	format := opts.Format
	if format == "" {
		format = "bin"
	}
	if err := shard.ValidateFormat(format); err != nil {
		return nil, err
	}
	if err := shard.ValidateCompress(opts.Compress); err != nil {
		return nil, err
	}
	if opts.ShardMaxBytes <= 0 {
		return nil, fmt.Errorf("shard_max_bytes is required and must be positive")
	}

	var (
		scan       *dataset.ScanResult
		customPlan []planShard
		err        error
	)
	if opts.PlanFile != "" {
		scan, err = dataset.ScanDir(opts.RootDir, opts.IOMode)
		if err != nil {
			return nil, err
		}
		customPlan, err = parsePlanFile(opts.PlanFile, scan.Files, format, opts.ShardMaxBytes)
		if err != nil {
			return nil, err
		}
	}

	uid, err := dataset.NewUID()
	if err != nil {
		return nil, err
	}

	var sqlitePath, defaultRoot string
	switch {
	case opts.DatasetDB != "":
		sqlitePath, err = filepath.Abs(opts.DatasetDB)
		if err != nil {
			return nil, fmt.Errorf("resolve dataset sqlite path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(sqlitePath), 0755); err != nil {
			return nil, fmt.Errorf("create dataset sqlite directory: %w", err)
		}
	case opts.DBDir != "":
		if err := os.MkdirAll(opts.DBDir, 0755); err != nil {
			return nil, fmt.Errorf("create dataset db directory: %w", err)
		}
		sqlitePath = dataset.DBPath(opts.DBDir, uid)
	case opts.StoreRoot != "":
		storeRoot, err := filepath.Abs(opts.StoreRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve store root: %w", err)
		}
		defaultRoot = filepath.Join(storeRoot, "datasets", dataset.DiscoveredDatasetKey(uid))
		sqlitePath = filepath.Join(defaultRoot, "dataset.db")
		if err := os.MkdirAll(defaultRoot, 0755); err != nil {
			return nil, fmt.Errorf("create dataset directory: %w", err)
		}
	default:
		dbDir := dataset.DefaultDBDir()
		if err := os.MkdirAll(dbDir, 0755); err != nil {
			return nil, fmt.Errorf("create dataset db directory: %w", err)
		}
		sqlitePath = dataset.DBPath(dbDir, uid)
	}

	if _, err := os.Stat(sqlitePath); err == nil {
		return nil, fmt.Errorf("dataset sqlite already exists: %s", sqlitePath)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat dataset sqlite: %w", err)
	}
	tempPath := sqlitePath + ".tmp-" + uid
	_ = os.Remove(tempPath)
	dsDB, err := db.OpenDatasetSQLite(tempPath, false)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	closed := false
	committed := false
	defer func() {
		if !closed {
			_ = dsDB.Close()
		}
		if !committed {
			_ = os.Remove(tempPath)
			_ = os.Remove(tempPath + "-journal")
			_ = os.Remove(tempPath + "-wal")
			_ = os.Remove(tempPath + "-shm")
		}
	}()

	store := dataset.NewDatasetStore(dsDB)
	if existing, err := store.Find(ctx, dataset.Filter{Limit: intPtr(1)}); err != nil {
		return nil, fmt.Errorf("check dataset sqlite: %w", err)
	} else if len(existing) > 0 {
		return nil, fmt.Errorf("dataset sqlite already contains dataset %s (%s)", existing[0].Name, existing[0].UID)
	}

	name := opts.Name
	if name == "" {
		name = filepath.Base(opts.RootDir)
	}
	var ds *dataset.Dataset
	if scan != nil {
		ds, err = dataset.CreateFromScan(ctx, store, scan, name, dataset.CreateOptions{
			UID:    uid,
			Status: "building",
		})
	} else {
		ds, err = dataset.CreateFromDirWithOptions(ctx, store, opts.RootDir, name, dataset.CreateOptions{
			UID:    uid,
			Status: "building",
			IOMode: opts.IOMode,
		})
	}
	if err != nil {
		return nil, err
	}
	ds, err = store.FindByID(ctx, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("re-fetch dataset: %w", err)
	}

	targetRoot := opts.TargetRoot
	if targetRoot == "" {
		switch {
		case defaultRoot != "":
			targetRoot = filepath.Join(defaultRoot, "shard")
		case opts.DBDir != "":
			// WebUI keeps many SQLite files in one directory. Isolate each
			// dataset's shard files by UID to avoid filename collisions.
			targetRoot = filepath.Join(opts.DBDir, uid, "shard")
		default:
			targetRoot = filepath.Join(filepath.Dir(sqlitePath), "shard")
		}
	}
	targetRoot, err = filepath.Abs(targetRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve shard root: %w", err)
	}
	meta := ds.Metadata
	if meta == nil {
		meta = map[string]any{}
	}
	meta["dataset_key"] = dataset.DiscoveredDatasetKey(uid)
	if defaultRoot != "" {
		meta["default_root"] = defaultRoot
	}
	meta["format"] = format
	meta["compress"] = opts.Compress
	meta["shard_max_bytes"] = opts.ShardMaxBytes
	meta["shard_root"] = targetRoot
	if _, ok := meta["create_time"]; !ok {
		meta["create_time"] = time.Now().UTC().Format(time.RFC3339)
	}
	if opts.ObjectRoot != "" {
		objRoot := opts.ObjectRoot
		if !strings.Contains(objRoot, "://") {
			objRoot, err = filepath.Abs(objRoot)
			if err != nil {
				return nil, fmt.Errorf("resolve shard object root: %w", err)
			}
		}
		meta["shard_object_root"] = objRoot
	}
	if opts.GroupRegex != "" {
		meta["group_regex"] = opts.GroupRegex
		meta["group_index"] = opts.GroupIndex
		meta["group_size"] = opts.GroupSize
	}
	if err := store.UpdateMetadata(ctx, ds.ID, meta); err != nil {
		return nil, fmt.Errorf("update dataset metadata: %w", err)
	}
	ds.Metadata = meta

	var count int
	if customPlan != nil {
		count, err = planShardsFromPlan(ctx, dsDB, store, ds, customPlan, scan)
	} else {
		count, err = planShards(ctx, dsDB, store, ds, format)
	}
	if err != nil {
		return nil, err
	}
	if err := dsDB.Close(); err != nil {
		return nil, fmt.Errorf("close dataset sqlite: %w", err)
	}
	closed = true
	if err := os.Rename(tempPath, sqlitePath); err != nil {
		return nil, fmt.Errorf("publish dataset sqlite: %w", err)
	}
	committed = true
	if opts.Pool != nil {
		if _, err := datasetreg.Sync(ctx, opts.Pool, sqlitePath); err != nil {
			_ = os.Remove(sqlitePath)
			return nil, fmt.Errorf("register dataset summary: %w", err)
		}
	}
	return &CreateResult{Dataset: ds, SQLitePath: sqlitePath, ShardCount: count}, nil
}

// CreateBuilt creates a dataset plan and synchronously packs it. It is
// intended for tests and legacy synchronous callers.
func CreateBuilt(ctx context.Context, opts CreateOptions) (*CreateResult, error) {
	res, err := Create(ctx, opts)
	if err != nil {
		return nil, err
	}
	if _, _, err := BuildAll(ctx, res.SQLitePath); err != nil {
		return nil, err
	}
	if opts.Pool != nil {
		if _, err := datasetreg.Sync(ctx, opts.Pool, res.SQLitePath); err != nil {
			return nil, fmt.Errorf("register dataset summary: %w", err)
		}
	}
	return res, nil
}

// BuildAll packs every planned shard, imports its metadata, and marks the
// dataset built. It is the synchronous convenience path; distributed builds
// call shard pack / dataset import-shard individually.
func BuildAll(ctx context.Context, sqlitePath string) (*dataset.Dataset, int, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, false)
	if err != nil {
		return nil, 0, fmt.Errorf("open dataset sqlite: %w", err)
	}
	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		dsDB.Close()
		return nil, 0, err
	}
	shardStore := shard.NewDatasetStore(dsDB)
	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		dsDB.Close()
		return nil, 0, err
	}
	count := 0
	for _, sh := range shards {
		if sh.State == "packed" {
			count++
			continue
		}
		res, err := shard.PackOne(ctx, shard.PackOneOptions{
			DB: dsDB, DatasetDBPath: sqlitePath, DatasetID: ds.ID, Seq: sh.Seq,
		})
		if err != nil {
			dsDB.Close()
			return nil, 0, err
		}
		if err := shardStore.MarkPacked(ctx, sh.ID, res.FileSize, res.Checksum); err != nil {
			dsDB.Close()
			return nil, 0, err
		}
		segs := make([]*shard.Segment, 0, len(res.Segments))
		for _, s := range res.Segments {
			segs = append(segs, &shard.Segment{
				Offset: s.Offset, Size: s.Size, Csize: s.Csize,
				File: s.FileID, FileOffset: s.FileOffset, FileSize: s.FileSize,
			})
		}
		if err := shardStore.UpdateSegmentPlacements(ctx, sh.ID, segs); err != nil {
			dsDB.Close()
			return nil, 0, err
		}
		for _, rec := range res.Replicas {
			if !supportedReplicaKind(rec.Kind) {
				continue
			}
			if err := shardStore.UpsertReplica(ctx, &shard.Replica{
				ShardID: sh.ID, Kind: rec.Kind, NodeIP: rec.NodeIP, Root: rec.Root,
				RelPath: rec.RelPath, State: rec.State, Priority: rec.Priority,
			}); err != nil {
				dsDB.Close()
				return nil, 0, err
			}
		}
		count++
	}
	dsDB.Close()
	return MarkBuilt(ctx, sqlitePath)
}

// BuildShards builds DATA shards for an existing planned dataset and marks it built.
func BuildShards(ctx context.Context, sqlitePath string) (*dataset.Dataset, int, error) {
	return BuildAll(ctx, sqlitePath)
}

// ImportResult summarizes one dataset import-shard call.
type ImportResult struct {
	DatasetUID string
	Shards     int
	Replicas   int
}

// ImportOptions controls optional PostgreSQL summary updates during import.
type ImportOptions struct {
	Pool *pgxpool.Pool
}

// ImportShard consumes shards.tsv/replicas.tsv and updates dataset SQLite.
func ImportShard(ctx context.Context, sqlitePath, metadataDir string) (*ImportResult, error) {
	return ImportShardWithOptions(ctx, sqlitePath, metadataDir, ImportOptions{})
}

// ImportShardWithOptions consumes shards.tsv/replicas.tsv, updates dataset
// SQLite, and optionally refreshes the PG dataset summary.
func ImportShardWithOptions(ctx context.Context, sqlitePath, metadataDir string,
	opts ImportOptions) (*ImportResult, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, false)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()

	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		return nil, err
	}
	if ds.Status == "built" {
		return nil, fmt.Errorf("dataset %s is already built; build-stage metadata cannot be imported", ds.UID)
	}
	shards, replicas, err := shardmeta.ReadDataset(metadataDir)
	if err != nil {
		return nil, err
	}
	if len(shards) == 0 {
		return nil, fmt.Errorf("metadata contains no shard rows")
	}

	shardMaxBytes := metaInt64(ds.Metadata, "shard_max_bytes")
	if shardMaxBytes <= 0 {
		return nil, fmt.Errorf("dataset %s metadata is missing shard_max_bytes", ds.UID)
	}
	shardStore := shard.NewDatasetStore(dsDB)
	result := &ImportResult{DatasetUID: ds.UID}
	importedSeqs := make([]int, 0, len(shards))
	for _, rec := range shards {
		if rec.DatasetUID != "" && rec.DatasetUID != ds.UID {
			return nil, fmt.Errorf("metadata belongs to dataset %s, not %s", rec.DatasetUID, ds.UID)
		}
		if rec.Type != "" && rec.Type != "DATA" {
			return nil, fmt.Errorf("dataset import-shard only accepts DATA shards, got %s", rec.Type)
		}
		if rec.FileSize > shardMaxBytes {
			return nil, fmt.Errorf("shard dataset_seq=%d size %d exceeds shard_max_bytes %d",
				rec.DatasetSeq, rec.FileSize, shardMaxBytes)
		}
		sh, err := shardStore.FindBySeq(ctx, ds.ID, rec.DatasetSeq)
		if err != nil {
			return nil, err
		}
		if sh.Checksum != "" && rec.Checksum != "" && sh.Checksum != rec.Checksum {
			return nil, fmt.Errorf("shard dataset_seq=%d checksum mismatch: sqlite=%s metadata=%s",
				rec.DatasetSeq, sh.Checksum, rec.Checksum)
		}
		if err := shardStore.MarkPacked(ctx, sh.ID, rec.FileSize, rec.Checksum); err != nil {
			return nil, err
		}
		if len(rec.Segments) > 0 {
			segs := make([]*shard.Segment, 0, len(rec.Segments))
			for _, s := range rec.Segments {
				segs = append(segs, &shard.Segment{
					Offset: s.Offset, Size: s.Size, Csize: s.Csize,
					File: s.FileID, FileOffset: s.FileOffset, FileSize: s.FileSize,
				})
			}
			if err := shardStore.UpdateSegmentPlacements(ctx, sh.ID, segs); err != nil {
				return nil, err
			}
		}
		result.Shards++
		importedSeqs = append(importedSeqs, rec.DatasetSeq)
	}

	for _, rec := range replicas {
		if !supportedReplicaKind(rec.Kind) {
			continue
		}
		if rec.DatasetUID != "" && rec.DatasetUID != ds.UID {
			return nil, fmt.Errorf("metadata belongs to dataset %s, not %s", rec.DatasetUID, ds.UID)
		}
		sh, err := shardStore.FindBySeq(ctx, ds.ID, rec.DatasetSeq)
		if err != nil {
			return nil, err
		}
		if err := shardStore.UpsertReplica(ctx, &shard.Replica{
			ShardID: sh.ID, Kind: rec.Kind, NodeIP: rec.NodeIP, Root: rec.Root,
			RelPath: rec.RelPath, State: rec.State, Priority: rec.Priority,
		}); err != nil {
			return nil, err
		}
		result.Replicas++
	}
	if opts.Pool != nil {
		seen := make(map[int]bool, len(importedSeqs))
		for _, seq := range importedSeqs {
			if seen[seq] {
				continue
			}
			seen[seq] = true
			if _, err := datasetreg.SyncShard(ctx, opts.Pool, sqlitePath, seq); err != nil {
				return nil, fmt.Errorf("update dataset shard summary seq=%d: %w", seq, err)
			}
		}
	}
	return result, nil
}

// AddReplica registers replicas from a replicas.tsv directory.
func AddReplica(ctx context.Context, sqlitePath, metadataDir string) (int, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, false)
	if err != nil {
		return 0, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()
	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		return 0, err
	}
	if ds.Status == "built" {
		return 0, fmt.Errorf("dataset %s is already built; replica records are build-stage only", ds.UID)
	}
	replicas, err := shardmeta.ReadDatasetReplicas(metadataDir)
	if err != nil {
		return 0, err
	}
	shardStore := shard.NewDatasetStore(dsDB)
	added := 0
	for _, rec := range replicas {
		if !supportedReplicaKind(rec.Kind) {
			continue
		}
		if rec.DatasetUID != "" && rec.DatasetUID != ds.UID {
			return 0, fmt.Errorf("metadata belongs to dataset %s, not %s", rec.DatasetUID, ds.UID)
		}
		sh, err := shardStore.FindBySeq(ctx, ds.ID, rec.DatasetSeq)
		if err != nil {
			return 0, err
		}
		if err := shardStore.UpsertReplica(ctx, &shard.Replica{
			ShardID: sh.ID, Kind: rec.Kind, NodeIP: rec.NodeIP, Root: rec.Root,
			RelPath: rec.RelPath, State: rec.State, Priority: rec.Priority,
		}); err != nil {
			return 0, err
		}
		added++
	}
	return added, nil
}

// RemoveReplica deletes replicas matching the given key.
func RemoveReplica(ctx context.Context, sqlitePath string, seq int, kind, nodeIP, root string) (int64, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, false)
	if err != nil {
		return 0, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()
	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		return 0, err
	}
	if ds.Status == "built" {
		return 0, fmt.Errorf("dataset %s is already built; replica records are frozen", ds.UID)
	}
	sh, err := shard.NewDatasetStore(dsDB).FindBySeq(ctx, ds.ID, seq)
	if err != nil {
		return 0, err
	}
	return shard.NewDatasetStore(dsDB).DeleteReplicas(ctx, sh.ID, kind, nodeIP, root)
}

// ListShards returns dataset shards, optionally filtered by state.
func ListShards(ctx context.Context, sqlitePath, state string) ([]*shard.Shard, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()
	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		return nil, err
	}
	shards, err := shard.NewDatasetStore(dsDB).FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, err
	}
	if state == "" {
		return shards, nil
	}
	out := make([]*shard.Shard, 0, len(shards))
	for _, sh := range shards {
		if sh.State == state {
			out = append(out, sh)
		}
	}
	return out, nil
}

// MarkBuiltOptions controls dataset finalization.
type MarkBuiltOptions struct {
	IOMode string        // stream: metadata checks only; legacy: re-read checksum
	Pool   *pgxpool.Pool // optional; when non-nil sync dataset summary in PG
}

// MarkBuilt validates all DATA shards and sets status=built.
func MarkBuilt(ctx context.Context, sqlitePath string) (*dataset.Dataset, int, error) {
	return MarkBuiltWithOptions(ctx, sqlitePath, MarkBuiltOptions{})
}

// MarkBuiltWithOptions validates all DATA shards and sets status=built.
func MarkBuiltWithOptions(ctx context.Context, sqlitePath string, opts MarkBuiltOptions) (*dataset.Dataset, int, error) {
	ioMode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return nil, 0, err
	}
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, false)
	if err != nil {
		return nil, 0, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()

	store := dataset.NewDatasetStore(dsDB)
	ds, err := FindSingle(ctx, store)
	if err != nil {
		return nil, 0, err
	}
	if ds.Status == "built" {
		if opts.Pool != nil {
			if _, err := datasetreg.Sync(ctx, opts.Pool, sqlitePath); err != nil {
				return nil, 0, fmt.Errorf("register dataset summary: %w", err)
			}
		}
		return ds, 0, nil
	}
	shardStore := shard.NewDatasetStore(dsDB)
	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("list dataset shards: %w", err)
	}
	if len(shards) == 0 {
		return nil, 0, fmt.Errorf("dataset has no DATA shards")
	}
	shardRoot := metaString(ds.Metadata, "shard_root")
	root := shardRoot
	if root == "" {
		root = filepath.Join(filepath.Dir(sqlitePath), "shard")
	}
	objectRoot := metaString(ds.Metadata, "shard_object_root")
	if objectRoot == "" {
		objectRoot = metaString(ds.Metadata, "object_root")
	}
	for _, sh := range shards {
		if sh.State != "packed" {
			return nil, 0, fmt.Errorf("shard %d is %s, want packed", sh.Seq, sh.State)
		}
		path := ""
		replicas, _ := shardStore.ListReplicas(ctx, sh.ID)
		for _, r := range replicas {
			if !supportedReplicaKind(r.Kind) {
				continue
			}
			rroot := r.Root
			if rroot == "" {
				rroot = root
			}
			if strings.Contains(rroot, "://") {
				continue
			}
			rel := r.RelPath
			if rel == "" {
				rel = sh.FilePath
			}
			p := filepath.Join(rroot, rel)
			if _, err := os.Stat(p); err == nil {
				path = p
				break
			}
		}
		if path == "" {
			path = filepath.Join(root, sh.FilePath)
			if _, err := os.Stat(path); err != nil && objectRoot != "" &&
				!strings.Contains(objectRoot, "://") {
				objectPath := filepath.Join(objectRoot, sh.FilePath)
				if _, objErr := os.Stat(objectPath); objErr == nil {
					path = objectPath
				}
			}
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, 0, fmt.Errorf("stat shard %s: %w", sh.FilePath, err)
		}
		if sh.FileSize > 0 && info.Size() != sh.FileSize {
			return nil, 0, fmt.Errorf("shard size mismatch: %s db=%d disk=%d",
				sh.FilePath, sh.FileSize, info.Size())
		}
		if ioMode.IsLegacy() {
			sum, err := ec.ChecksumFile(path)
			if err != nil {
				return nil, 0, fmt.Errorf("validate shard %s: %w", sh.FilePath, err)
			}
			if sh.Checksum != "" && sum != sh.Checksum {
				return nil, 0, fmt.Errorf("shard checksum mismatch: %s", sh.FilePath)
			}
		}
	}
	if _, err := shardStore.DeleteAllReplicas(ctx); err != nil {
		return nil, 0, fmt.Errorf("clean build-stage replicas: %w", err)
	}
	if ds.Metadata == nil {
		ds.Metadata = map[string]any{}
	}
	ds.Metadata["shard_count"] = len(shards)
	ds.Metadata["build_completed_at"] = time.Now().UTC().Format(time.RFC3339)
	if err := store.UpdateMetadata(ctx, ds.ID, ds.Metadata); err != nil {
		return nil, 0, fmt.Errorf("update shard_count: %w", err)
	}
	if err := store.UpdateStatus(ctx, ds.ID, "built"); err != nil {
		return nil, 0, fmt.Errorf("mark dataset built: %w", err)
	}
	if err := dsDB.Close(); err != nil {
		return nil, 0, fmt.Errorf("close dataset sqlite: %w", err)
	}
	if err := os.Chmod(sqlitePath, 0444); err != nil {
		return nil, 0, fmt.Errorf("freeze dataset sqlite: %w", err)
	}
	ds.Status = "built"
	if opts.Pool != nil {
		if _, err := datasetreg.Sync(ctx, opts.Pool, sqlitePath); err != nil {
			return nil, 0, fmt.Errorf("register dataset summary: %w", err)
		}
	}
	return ds, len(shards), nil
}

// FindSQLitePaths returns dataset SQLite paths under root. It supports both
// the flat <uid>.db layout and the fixed <dataset_key>/dataset.db layout.
func FindSQLitePaths(root string) ([]string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve dataset root: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("stat dataset root %s: %w", abs, err)
	}
	if !info.IsDir() {
		if strings.HasSuffix(abs, ".db") {
			return []string{abs}, nil
		}
		return nil, fmt.Errorf("dataset root %s is not a directory", abs)
	}

	seen := make(map[string]struct{})
	paths := make([]string, 0)
	add := func(path string) {
		if _, ok := seen[path]; ok {
			return
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			return
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}

	add(filepath.Join(abs, "dataset.db"))
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("read dataset root %s: %w", abs, err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			add(filepath.Join(abs, entry.Name(), "dataset.db"))
			continue
		}
		if strings.HasSuffix(entry.Name(), ".db") {
			add(filepath.Join(abs, entry.Name()))
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// Scan lists datasets in a dataset directory.
func Scan(ctx context.Context, dbDir string) ([]Info, error) {
	paths, err := FindSQLitePaths(dbDir)
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, path := range paths {
		info, err := LoadInfo(ctx, path)
		if err != nil {
			return nil, err
		}
		out = append(out, info...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Dataset.Name != out[j].Dataset.Name {
			return out[i].Dataset.Name < out[j].Dataset.Name
		}
		return out[i].Dataset.UID < out[j].Dataset.UID
	})
	return out, nil
}

// LoadInfo opens one dataset SQLite and returns its dataset and DATA shards.
func LoadInfo(ctx context.Context, sqlitePath string) ([]Info, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite %s: %w", sqlitePath, err)
	}
	defer dsDB.Close()

	store := dataset.NewDatasetStore(dsDB)
	datasets, err := store.Find(ctx, dataset.Filter{})
	if err != nil {
		return nil, fmt.Errorf("list datasets in %s: %w", sqlitePath, err)
	}
	shardStore := shard.NewDatasetStore(dsDB)
	out := make([]Info, 0, len(datasets))
	for _, ds := range datasets {
		shards, err := shardStore.FindByDataset(ctx, ds.ID)
		if err != nil {
			return nil, fmt.Errorf("list shards for dataset %s: %w", ds.UID, err)
		}
		out = append(out, Info{Dataset: ds, SQLitePath: sqlitePath, ShardCount: len(shards)})
	}
	return out, nil
}

// FindSQLiteByUID returns the dataset SQLite path without opening it. It
// supports flat <uid>.db, fixed <dataset_key>/dataset.db, and a dataset
// directory containing dataset.db.
func FindSQLiteByUID(dbDir, uid string) (string, error) {
	if err := dataset.ValidateUID(uid); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(dbDir)
	if err != nil {
		return "", fmt.Errorf("resolve dataset root: %w", err)
	}
	candidates := []string{
		dataset.DBPath(abs, uid),
		filepath.Join(abs, dataset.DiscoveredDatasetKey(uid), "dataset.db"),
		filepath.Join(abs, "dataset.db"),
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path, nil
		}
	}
	return "", fmt.Errorf("dataset %s not found under %s", uid, abs)
}

// FindInfoByUID finds one dataset by UID in flat or fixed-directory layout.
func FindInfoByUID(ctx context.Context, dbDir, uid string) (*Info, error) {
	path, err := FindSQLiteByUID(dbDir, uid)
	if err != nil {
		return nil, err
	}
	infos, err := LoadInfo(ctx, path)
	if err != nil {
		return nil, err
	}
	for i := range infos {
		if infos[i].Dataset.UID == uid {
			return &infos[i], nil
		}
	}
	return nil, fmt.Errorf("dataset %s not found in %s", uid, path)
}

// LoadInfoByUID opens a dataset by UID in flat or fixed-directory layout.
func LoadInfoByUID(ctx context.Context, dbDir, uid string) (*Info, error) {
	return FindInfoByUID(ctx, dbDir, uid)
}

// FindSingle returns the only dataset row in a dataset SQLite.
func FindSingle(ctx context.Context, store *dataset.DatasetStore) (*dataset.Dataset, error) {
	limit := 1
	all, err := store.Find(ctx, dataset.Filter{Limit: &limit})
	if err != nil {
		return nil, fmt.Errorf("list dataset: %w", err)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("dataset sqlite contains no dataset")
	}
	return all[0], nil
}

// planShards writes the grouping plan into t_shard/t_segment without packing.
func planShards(ctx context.Context, dsDB *sql.DB, store *dataset.DatasetStore,
	ds *dataset.Dataset, format string) (int, error) {
	files, err := store.ListFiles(ctx, ds.ID)
	if err != nil {
		return 0, fmt.Errorf("list dataset files: %w", err)
	}
	shardMaxBytes := metaInt64(ds.Metadata, "shard_max_bytes")
	groupRegex := metaString(ds.Metadata, "group_regex")
	var defs []dataset.ShardDef
	if groupRegex != "" {
		defs, err = dataset.GenerateShardDefsGrouped(files, shardMaxBytes, ds.ID, format,
			groupRegex, int(metaInt64(ds.Metadata, "group_index")), int(metaInt64(ds.Metadata, "group_size")))
		if err != nil {
			return 0, err
		}
	} else {
		defs, err = dataset.GenerateShardDefsForFormat(files, shardMaxBytes, ds.ID, format)
		if err != nil {
			return 0, err
		}
	}
	fileIDs, err := store.FileIDsByPath(ctx, ds.ID)
	if err != nil {
		return 0, fmt.Errorf("resolve file ids: %w", err)
	}

	shardStore := shard.NewDatasetStore(dsDB)
	for _, def := range defs {
		logicalPath := fmt.Sprintf("%04d.%s", def.Seq, format)
		sh := &shard.Shard{
			Seq:      def.Seq,
			FilePath: logicalPath,
			State:    "planned",
			Type:     "DATA",
			Dataset:  sql.NullInt64{Int64: int64(ds.ID), Valid: true},
		}
		if err := shardStore.CreateShard(ctx, sh); err != nil {
			return 0, fmt.Errorf("plan shard %d: %w", def.Seq, err)
		}
		segs := make([]*shard.Segment, 0, len(def.Segments))
		for _, seg := range def.Segments {
			segs = append(segs, &shard.Segment{
				Size:       seg.SegmentSize,
				File:       fileIDs[seg.FilePath],
				FileOffset: seg.FileOffset,
				FileSize:   seg.FileSize,
			})
		}
		if err := shardStore.ReplaceSegments(ctx, sh.ID, segs); err != nil {
			return 0, fmt.Errorf("plan segments for shard %d: %w", def.Seq, err)
		}
	}

	if ds.Metadata == nil {
		ds.Metadata = map[string]any{}
	}
	ds.Metadata["shard_count"] = len(defs)
	if err := store.UpdateMetadata(ctx, ds.ID, ds.Metadata); err != nil {
		return 0, fmt.Errorf("update shard_count: %w", err)
	}
	return len(defs), nil
}

func intPtr(v int) *int { return &v }

func supportedReplicaKind(kind string) bool {
	return kind == "global" || kind == "node" || kind == "object"
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}
