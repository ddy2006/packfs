package shard

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/shardmeta"
	"github.com/kaichao/gopkg/errors"
)

// PackOneOptions selects one planned DATA shard to pack.
type PackOneOptions struct {
	DB            *sql.DB
	DatasetDBPath string
	DatasetID     int // 0 = the single dataset in the SQLite file
	Seq           int
	OutputDir     string // optional override
	IOMode        string // stream / legacy; only affects bin
	ChunkSize     int
}

// PackOneResult is the data-plane output for one DATA shard.
type PackOneResult struct {
	DatasetUID  string
	DatasetKey  string
	Seq         int
	LogicalPath string
	OutputPath  string
	FileSize    int64
	SHA256      string
	Segments    []shardmeta.SegmentRecord
	Replicas    []shardmeta.ReplicaRecord
}

// PackOne packs one shard from the dataset plan without writing SQLite.
func PackOne(ctx context.Context, opts PackOneOptions) (*PackOneResult, error) {
	if opts.DB == nil {
		return nil, errors.E("dataset sqlite is required")
	}

	ds, err := loadDatasetForPack(ctx, opts.DB, opts.DatasetID)
	if err != nil {
		return nil, err
	}
	format := metaString(ds.metadata, "format")
	if format == "" {
		format = "bin"
	}
	compress := metaString(ds.metadata, "compress")
	shardMaxBytes := metaInt64(ds.metadata, "shard_max_bytes")
	if shardMaxBytes <= 0 {
		return nil, errors.E("dataset metadata is missing shard_max_bytes", "dataset_uid", ds.uid)
	}

	shardID, logicalPath, err := findPlannedShard(ctx, opts.DB, ds.id, opts.Seq)
	if err != nil {
		return nil, err
	}
	segs, err := loadPlanSegments(ctx, opts.DB, shardID)
	if err != nil {
		return nil, err
	}
	if len(segs) == 0 {
		return nil, errors.E("planned shard has no segments", "dataset_seq", opts.Seq)
	}

	outputDir := opts.OutputDir
	if outputDir == "" {
		outputDir = metaString(ds.metadata, "shard_root")
	}
	if outputDir == "" {
		if opts.DatasetDBPath == "" {
			return nil, errors.E("output directory is required when shard_root is not set")
		}
		outputDir = filepath.Join(filepath.Dir(opts.DatasetDBPath), "shard")
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return nil, errors.WrapE(err, "resolve output directory")
	}
	outputPath := filepath.Join(outputDir, logicalPath)

	defs := make([]SegmentDef, len(segs))
	for i, s := range segs {
		defs[i] = SegmentDef{
			Path: s.path, Offset: s.fileOffset, Size: s.size,
			FileID: s.fileID, FileSize: s.fileSize,
		}
	}
	cfg := MakeConfig{
		Format:     format,
		Compress:   compress,
		SourceRoot: ds.currentPath,
		IOMode:     opts.IOMode,
		ChunkSize:  opts.ChunkSize,
	}
	res, err := PackShardFile(cfg, defs, outputPath)
	if err != nil {
		return nil, err
	}
	if res.Size > shardMaxBytes {
		return nil, errors.E("packed shard exceeds shard_max_bytes",
			"dataset_seq", opts.Seq, "size", res.Size, "shard_max_bytes", shardMaxBytes)
	}

	out := &PackOneResult{
		DatasetUID:  ds.uid,
		DatasetKey:  metaString(ds.metadata, "dataset_key"),
		Seq:         opts.Seq,
		LogicalPath: logicalPath,
		OutputPath:  outputPath,
		FileSize:    res.Size,
		SHA256:      res.Checksum,
	}
	for _, si := range res.SegmentInfos {
		out.Segments = append(out.Segments, shardmeta.SegmentRecord{
			FileID: si.FileID, Offset: si.Offset, Size: si.Size, Csize: si.Csize,
			FileOffset: si.FileOffset, FileSize: si.FileSize,
		})
	}
	out.Replicas = []shardmeta.ReplicaRecord{{
		DatasetUID: ds.uid,
		DatasetSeq: opts.Seq,
		Kind:       "global",
		Root:       outputDir,
		RelPath:    logicalPath,
		State:      "online",
		Priority:   0,
	}}
	return out, nil
}

type datasetForPack struct {
	id          int
	uid         string
	metadata    map[string]any
	currentPath string
}

func loadDatasetForPack(ctx context.Context, db *sql.DB, datasetID int) (*datasetForPack, error) {
	query := `SELECT id, uid, COALESCE(metadata,'{}'), COALESCE(current_path,'')
	          FROM t_dataset`
	var row *sql.Row
	if datasetID > 0 {
		row = db.QueryRowContext(ctx, query+` WHERE id = ?`, datasetID)
	} else {
		row = db.QueryRowContext(ctx, query+` ORDER BY id LIMIT 1`)
	}
	ds := &datasetForPack{}
	var raw []byte
	if err := row.Scan(&ds.id, &ds.uid, &raw, &ds.currentPath); err != nil {
		if err == sql.ErrNoRows {
			return nil, errors.E("dataset not found")
		}
		return nil, errors.WrapE(err, "load dataset")
	}
	ds.metadata = map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &ds.metadata)
	}
	return ds, nil
}

func findPlannedShard(ctx context.Context, db *sql.DB, datasetID, seq int) (int, string, error) {
	var id int
	var logicalPath, state string
	err := db.QueryRowContext(ctx,
		`SELECT id, logical_path, COALESCE(state,'planned')
		 FROM t_shard WHERE dataset = ? AND seq = ?`, datasetID, seq).
		Scan(&id, &logicalPath, &state)
	if err == sql.ErrNoRows {
		return 0, "", errors.E("shard not found", "dataset_seq", seq)
	}
	if err != nil {
		return 0, "", errors.WrapE(err, "query planned shard", "dataset_seq", seq)
	}
	if state != "planned" && state != "packed" {
		return 0, "", errors.E("shard has invalid state", "dataset_seq", seq, "state", state)
	}
	// Repacking is allowed; the file is regenerated and checksum re-verified.
	return id, logicalPath, nil
}

type planSegment struct {
	fileID     int
	path       string
	fileOffset int64
	size       int64
	fileSize   int64
}

func loadPlanSegments(ctx context.Context, db *sql.DB, shardID int) ([]planSegment, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT seg.file, f.file_path, COALESCE(seg.file_offset,0), COALESCE(seg.size,0),
		        COALESCE(f.file_size,0)
		 FROM t_segment seg
		 JOIN t_file f ON f.id = seg.file
		 WHERE seg.shard = ?
		 ORDER BY seg.id`, shardID)
	if err != nil {
		return nil, errors.WrapE(err, "list plan segments", "shard_id", shardID)
	}
	defer rows.Close()

	var out []planSegment
	for rows.Next() {
		var s planSegment
		if err := rows.Scan(&s.fileID, &s.path, &s.fileOffset, &s.size, &s.fileSize); err != nil {
			return nil, errors.WrapE(err, "scan plan segment")
		}
		out = append(out, s)
	}
	return out, rows.Err()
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
