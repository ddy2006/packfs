package shard

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/kaichao/gopkg/errors"
)

// DatasetStore writes DATA shards into a per-dataset SQLite file.
type DatasetStore struct {
	DB *sql.DB
}

func NewDatasetStore(db *sql.DB) *DatasetStore { return &DatasetStore{DB: db} }

func (s *DatasetStore) CreateShard(ctx context.Context, sh *Shard) error {
	datasetID := int(sh.Dataset.Int64)
	if datasetID <= 0 {
		return errors.E("dataset id is required for dataset shard")
	}

	seq := sh.Seq
	if seq < 0 {
		// Reuse the existing seq for an idempotent re-run of the same shard;
		// otherwise allocate the next local seq.
		err := s.DB.QueryRowContext(ctx,
			`SELECT seq FROM t_shard WHERE dataset = ? AND logical_path = ?`,
			datasetID, sh.FilePath).Scan(&seq)
		if err == sql.ErrNoRows {
			if err := s.DB.QueryRowContext(ctx,
				`SELECT COALESCE(MAX(seq), -1) + 1 FROM t_shard WHERE dataset = ?`,
				datasetID).Scan(&seq); err != nil {
				return errors.WrapE(err, "allocate shard seq", "dataset", datasetID)
			}
		} else if err != nil {
			return errors.WrapE(err, "find existing shard seq", "dataset", datasetID, "logical_path", sh.FilePath)
		}
	}
	sh.Seq = seq
	if sh.State == "" {
		sh.State = "packed"
	}

	metadataJSON, _ := json.Marshal(sh.Metadata)
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO t_shard (seq, logical_path, state, file_size, type, metadata, checksum, last_check, dataset)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(dataset, logical_path) DO UPDATE SET
		   seq=excluded.seq, state=excluded.state, file_size=excluded.file_size,
		   type=excluded.type, metadata=excluded.metadata, checksum=excluded.checksum,
		   last_check=excluded.last_check`,
		sh.Seq, sh.FilePath, sh.State, sh.FileSize, sh.Type, string(metadataJSON),
		sh.Checksum, nullTimeValue(sh.LastCheck), datasetID)
	if err != nil {
		return errors.WrapE(err, "upsert dataset shard", "logical_path", sh.FilePath)
	}

	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM t_shard WHERE dataset = ? AND logical_path = ?`,
		datasetID, sh.FilePath).Scan(&sh.ID); err != nil {
		return errors.WrapE(err, "query shard id")
	}
	return nil
}

func (s *DatasetStore) ReplaceSegments(ctx context.Context, shardID int, segs []*Segment) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.WrapE(err, "begin tx for replace segments")
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM t_segment WHERE shard = ?`, shardID); err != nil {
		return errors.WrapE(err, "delete old segments", "shard_id", shardID)
	}
	for _, seg := range segs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO t_segment (offset, size, csize, shard, file, file_offset, file_size)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			seg.Offset, seg.Size, seg.Csize, shardID, seg.File, seg.FileOffset, seg.FileSize); err != nil {
			return errors.WrapE(err, "insert segment")
		}
	}
	return errors.WrapE(tx.Commit(), "commit segments")
}

func (s *DatasetStore) FindByDataset(ctx context.Context, datasetID int) ([]*Shard, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, seq, logical_path, COALESCE(state,'packed'), COALESCE(file_size,0),
		        type, COALESCE(metadata,'{}'), COALESCE(checksum,''),
		        COALESCE(last_check,''), dataset
		 FROM t_shard WHERE dataset = ? ORDER BY seq, logical_path`, datasetID)
	if err != nil {
		return nil, errors.WrapE(err, "find dataset shards", "dataset_id", datasetID)
	}
	defer rows.Close()
	return scanShardRows(rows)
}

// ListShardsPage returns one page of dataset shards and the total count.
func (s *DatasetStore) ListShardsPage(ctx context.Context, datasetID int, state string, limit, offset int) ([]*Shard, int, error) {
	where := "dataset = ?"
	args := []any{datasetID}
	if state != "" {
		where += " AND state = ?"
		args = append(args, state)
	}
	var total int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM t_shard WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, errors.WrapE(err, "count dataset shards", "dataset_id", datasetID)
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, seq, logical_path, COALESCE(state,'packed'), COALESCE(file_size,0),
		        type, COALESCE(metadata,'{}'), COALESCE(checksum,''),
		        COALESCE(last_check,''), dataset
		 FROM t_shard WHERE `+where+`
		 ORDER BY seq, logical_path LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return nil, 0, errors.WrapE(err, "list dataset shards page", "dataset_id", datasetID)
	}
	defer rows.Close()
	shards, err := scanShardRows(rows)
	if err != nil {
		return nil, 0, err
	}
	return shards, total, nil
}

func scanShardRows(rows *sql.Rows) ([]*Shard, error) {
	var shards []*Shard
	for rows.Next() {
		sh := &Shard{}
		var metadataBytes []byte
		var lastCheck string
		if err := rows.Scan(&sh.ID, &sh.Seq, &sh.FilePath, &sh.State, &sh.FileSize,
			&sh.Type, &metadataBytes, &sh.Checksum, &lastCheck, &sh.Dataset); err != nil {
			return nil, errors.WrapE(err, "scan dataset shard row")
		}
		if lastCheck != "" {
			if t, err := time.Parse("2006-01-02 15:04:05", lastCheck); err == nil {
				sh.LastCheck = t
			}
		}
		sh.Metadata = make(map[string]any)
		if len(metadataBytes) > 0 {
			_ = json.Unmarshal(metadataBytes, &sh.Metadata)
		}
		shards = append(shards, sh)
	}
	return shards, rows.Err()
}

// CountSegmentsByShards returns segment counts keyed by shard id.
func (s *DatasetStore) CountSegmentsByShards(ctx context.Context, shardIDs []int) (map[int]int, error) {
	out := make(map[int]int, len(shardIDs))
	if len(shardIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(shardIDs))
	args := make([]any, len(shardIDs))
	for i, id := range shardIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT shard, COUNT(*) FROM t_segment
		 WHERE shard IN (`+strings.Join(placeholders, ",")+`) GROUP BY shard`, args...)
	if err != nil {
		return nil, errors.WrapE(err, "count shard segments")
	}
	defer rows.Close()
	for rows.Next() {
		var shardID, count int
		if err := rows.Scan(&shardID, &count); err != nil {
			return nil, errors.WrapE(err, "scan shard segment count")
		}
		out[shardID] = count
	}
	return out, rows.Err()
}

// CountReplicasByShards returns replica counts keyed by shard id.
func (s *DatasetStore) CountReplicasByShards(ctx context.Context, shardIDs []int) (map[int]int, error) {
	out := make(map[int]int, len(shardIDs))
	if len(shardIDs) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(shardIDs))
	args := make([]any, len(shardIDs))
	for i, id := range shardIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT shard, COUNT(*) FROM t_shard_replica
		 WHERE shard IN (`+strings.Join(placeholders, ",")+`) GROUP BY shard`, args...)
	if err != nil {
		return nil, errors.WrapE(err, "count shard replicas")
	}
	defer rows.Close()
	for rows.Next() {
		var shardID, count int
		if err := rows.Scan(&shardID, &count); err != nil {
			return nil, errors.WrapE(err, "scan shard replica count")
		}
		out[shardID] = count
	}
	return out, rows.Err()
}

// FindBySeq returns one shard by dataset-local seq.
func (s *DatasetStore) FindBySeq(ctx context.Context, datasetID, seq int) (*Shard, error) {
	sh := &Shard{}
	var metadataBytes []byte
	var lastCheck string
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, seq, logical_path, COALESCE(state,'packed'), COALESCE(file_size,0),
		        type, COALESCE(metadata,'{}'), COALESCE(checksum,''),
		        COALESCE(last_check,''), dataset
		 FROM t_shard WHERE dataset = ? AND seq = ?`, datasetID, seq).Scan(
		&sh.ID, &sh.Seq, &sh.FilePath, &sh.State, &sh.FileSize, &sh.Type,
		&metadataBytes, &sh.Checksum, &lastCheck, &sh.Dataset)
	if err == sql.ErrNoRows {
		return nil, errors.E("dataset shard not found", "dataset_id", datasetID, "seq", seq)
	}
	if err != nil {
		return nil, errors.WrapE(err, "find dataset shard by seq")
	}
	if lastCheck != "" {
		if t, err := time.Parse("2006-01-02 15:04:05", lastCheck); err == nil {
			sh.LastCheck = t
		}
	}
	sh.Metadata = map[string]any{}
	if len(metadataBytes) > 0 {
		_ = json.Unmarshal(metadataBytes, &sh.Metadata)
	}
	return sh, nil
}

// MarkPacked updates one shard with the result of a data-plane pack.
func (s *DatasetStore) MarkPacked(ctx context.Context, shardID int, fileSize int64, checksum string) error {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE t_shard SET state='packed', file_size=?, checksum=?, last_check=?
		 WHERE id=?`, fileSize, checksum, time.Now(), shardID)
	return errors.WrapE(err, "mark shard packed", "shard_id", shardID)
}

// UpdateSegmentPlacements applies physical offsets from a pack result.
func (s *DatasetStore) UpdateSegmentPlacements(ctx context.Context, shardID int, segs []*Segment) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return errors.WrapE(err, "begin segment placement tx")
	}
	defer tx.Rollback()
	for _, seg := range segs {
		res, err := tx.ExecContext(ctx,
			`UPDATE t_segment SET offset=?, size=?, csize=?
			 WHERE shard=? AND file=? AND COALESCE(file_offset,0)=?`,
			seg.Offset, seg.Size, seg.Csize, shardID, seg.File, seg.FileOffset)
		if err != nil {
			return errors.WrapE(err, "update segment placement", "shard_id", shardID)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errors.E("plan segment not found for pack result", "shard_id", shardID,
				"file_id", seg.File, "file_offset", seg.FileOffset)
		}
	}
	return errors.WrapE(tx.Commit(), "commit segment placements")
}

func (s *DatasetStore) FindByFilePath(ctx context.Context, datasetID int, filePath string) (*Shard, error) {
	sh := &Shard{}
	var metadataBytes []byte
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, seq, logical_path, COALESCE(state,'packed'), COALESCE(file_size,0),
		        type, COALESCE(metadata,'{}'), COALESCE(checksum,''), dataset
		 FROM t_shard WHERE dataset = ? AND logical_path = ?`,
		datasetID, filePath).Scan(
		&sh.ID, &sh.Seq, &sh.FilePath, &sh.State, &sh.FileSize, &sh.Type,
		&metadataBytes, &sh.Checksum, &sh.Dataset)
	if err == sql.ErrNoRows {
		return nil, errors.E("dataset shard not found", "dataset_id", datasetID, "logical_path", filePath)
	}
	if err != nil {
		return nil, errors.WrapE(err, "find dataset shard")
	}
	sh.Metadata = make(map[string]any)
	if len(metadataBytes) > 0 {
		_ = json.Unmarshal(metadataBytes, &sh.Metadata)
	}
	return sh, nil
}

func nullTimeValue(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func nullStringValue(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// UpsertReplica inserts or updates one physical replica of a dataset shard.
func (s *DatasetStore) UpsertReplica(ctx context.Context, r *Replica) error {
	if r.State == "" {
		r.State = "online"
	}
	metadataJSON, _ := json.Marshal(r.Metadata)
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO t_shard_replica
		   (shard, kind, node_ip, root, rel_path, state, priority, metadata, last_check)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(shard, kind, COALESCE(node_ip, ''), root, rel_path) DO UPDATE SET
		   state=excluded.state, priority=excluded.priority,
		   metadata=excluded.metadata, last_check=excluded.last_check`,
		r.ShardID, r.Kind, nullStringValue(r.NodeIP), r.Root, r.RelPath,
		r.State, r.Priority, string(metadataJSON), nullTimeValue(r.LastCheck))
	if err != nil {
		return errors.WrapE(err, "upsert shard replica", "shard_id", r.ShardID)
	}
	if r.ID == 0 {
		if err := s.DB.QueryRowContext(ctx,
			`SELECT id FROM t_shard_replica
			 WHERE shard = ? AND kind = ? AND COALESCE(node_ip,'') = ?
			   AND root = ? AND rel_path = ?`,
			r.ShardID, r.Kind, r.NodeIP, r.Root, r.RelPath).Scan(&r.ID); err != nil {
			return errors.WrapE(err, "query shard replica id")
		}
	}
	return nil
}

// ClearGlobalReplicaRoots clears root on global replicas whose root equals
// root, so readers resolve them against the dataset's shard_root. UPDATE OR
// REPLACE handles a pre-existing empty-root replica with the same key.
func (s *DatasetStore) ClearGlobalReplicaRoots(ctx context.Context, root string) (int64, error) {
	if root == "" {
		return 0, nil
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE OR REPLACE t_shard_replica SET root = ''
		 WHERE kind = 'global' AND root = ?`, root)
	if err != nil {
		return 0, errors.WrapE(err, "clear global shard replica roots", "root", root)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, errors.WrapE(err, "count cleared shard replicas")
	}
	return n, nil
}

// ListReplicas returns all replicas of a shard ordered by priority.
func (s *DatasetStore) ListReplicas(ctx context.Context, shardID int) ([]*Replica, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, shard, kind, COALESCE(node_ip,''), root, rel_path, state,
		        priority, COALESCE(metadata,'{}'), COALESCE(last_check,'')
		 FROM t_shard_replica WHERE shard = ? ORDER BY priority, id`, shardID)
	if err != nil {
		return nil, errors.WrapE(err, "list shard replicas", "shard_id", shardID)
	}
	defer rows.Close()

	var out []*Replica
	for rows.Next() {
		r := &Replica{}
		var metadataBytes []byte
		var lastCheck string
		if err := rows.Scan(&r.ID, &r.ShardID, &r.Kind, &r.NodeIP, &r.Root,
			&r.RelPath, &r.State, &r.Priority, &metadataBytes, &lastCheck); err != nil {
			return nil, errors.WrapE(err, "scan shard replica")
		}
		r.Metadata = map[string]any{}
		if len(metadataBytes) > 0 {
			_ = json.Unmarshal(metadataBytes, &r.Metadata)
		}
		if lastCheck != "" {
			if t, err := time.Parse("2006-01-02 15:04:05", lastCheck); err == nil {
				r.LastCheck = t
			}
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DeleteReplica removes one replica by id.
func (s *DatasetStore) DeleteReplica(ctx context.Context, id int) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM t_shard_replica WHERE id = ?`, id)
	return errors.WrapE(err, "delete shard replica", "id", id)
}

// DeleteReplicas removes replicas matching non-empty key fields.
func (s *DatasetStore) DeleteReplicas(ctx context.Context, shardID int, kind, nodeIP, root string) (int64, error) {
	query := `DELETE FROM t_shard_replica WHERE shard = ?`
	args := []any{shardID}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, kind)
	}
	if nodeIP != "" {
		query += ` AND COALESCE(node_ip,'') = ?`
		args = append(args, nodeIP)
	}
	if root != "" {
		query += ` AND root = ?`
		args = append(args, root)
	}
	res, err := s.DB.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, errors.WrapE(err, "delete shard replicas", "shard_id", shardID)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *DatasetStore) ListUnpackInfo(ctx context.Context, shardID int) ([]UnpackInfo, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT f.file_path, seg.offset, seg.size, COALESCE(seg.csize, 0),
		        COALESCE(seg.file_offset, 0), COALESCE(f.file_size, 0)
		 FROM t_segment seg JOIN t_file f ON f.id = seg.file
		 WHERE seg.shard = ? ORDER BY seg.offset`, shardID)
	if err != nil {
		return nil, errors.WrapE(err, "list unpack info", "shard_id", shardID)
	}
	defer rows.Close()
	var infos []UnpackInfo
	for rows.Next() {
		var info UnpackInfo
		if err := rows.Scan(&info.FilePath, &info.Offset, &info.Size, &info.Csize,
			&info.FileOffset, &info.FileSize); err != nil {
			return nil, errors.WrapE(err, "scan unpack info")
		}
		infos = append(infos, info)
	}
	return infos, rows.Err()
}
