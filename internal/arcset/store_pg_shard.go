package arcset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ShardRow is one row of the global t_shard table.
type ShardRow struct {
	ID         int64
	ArcsetID   int64
	DatasetRef *int64
	DatasetKey *string
	Seq        *int
	StripeSeq  *int
	GroupNo    *int
	Pos        *int
	Partition  *int
	// FilePath is the canonical logical path (t_shard.logical_path).
	FilePath  string
	FileSize  int64
	Type      string
	Metadata  map[string]any
	SHA256    *string
	LastCheck *time.Time
}

const shardSelect = `SELECT id, arcset, dataset_ref, dataset_key, seq, stripe_seq,
	group_no, pos, partition, logical_path, file_size, type,
	COALESCE(metadata,'{}'::jsonb), sha256, last_check
	FROM t_shard`

func scanShard(row pgx.Row) (*ShardRow, error) {
	sh := &ShardRow{}
	var metadata []byte
	err := row.Scan(&sh.ID, &sh.ArcsetID, &sh.DatasetRef, &sh.DatasetKey, &sh.Seq,
		&sh.StripeSeq, &sh.GroupNo, &sh.Pos, &sh.Partition, &sh.FilePath,
		&sh.FileSize, &sh.Type, &metadata, &sh.SHA256, &sh.LastCheck)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan shard: %w", err)
	}
	sh.Metadata = map[string]any{}
	if len(metadata) > 0 {
		_ = json.Unmarshal(metadata, &sh.Metadata)
	}
	return sh, nil
}

func (s *PGStore) ListShards(ctx context.Context, arcsetID int64) ([]*ShardRow, error) {
	rows, err := s.Pool.Query(ctx, shardSelect+` WHERE arcset = $1 ORDER BY id`, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list shards: %w", err)
	}
	defer rows.Close()
	return scanShardRows(rows)
}

// ShardFilter narrows an arcset shard query.
type ShardFilter struct {
	Type      string
	GroupNo   *int
	StripeSeq *int
	Pos       *int
}

// ListShardsPage returns one filtered page of arcset shards and the total
// count. The filter is applied before pagination.
func (s *PGStore) ListShardsPage(ctx context.Context, arcsetID int64, filter ShardFilter, limit, offset int) ([]*ShardRow, int, error) {
	where := "arcset = $1"
	args := []any{arcsetID}
	add := func(column string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(" AND %s = $%d", column, len(args))
	}
	if filter.Type != "" {
		add("type", filter.Type)
	}
	if filter.GroupNo != nil {
		add("group_no", *filter.GroupNo)
	}
	if filter.StripeSeq != nil {
		add("stripe_seq", *filter.StripeSeq)
	}
	if filter.Pos != nil {
		add("pos", *filter.Pos)
	}

	var total int
	if err := s.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_shard WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count shards: %w", err)
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	query := shardSelect + ` WHERE ` + where +
		fmt.Sprintf(` ORDER BY id LIMIT $%d OFFSET $%d`, len(pageArgs)-1, len(pageArgs))
	rows, err := s.Pool.Query(ctx, query, pageArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("list shards page: %w", err)
	}
	defer rows.Close()
	out, err := scanShardRows(rows)
	if err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func scanShardRows(rows pgx.Rows) ([]*ShardRow, error) {
	var out []*ShardRow
	for rows.Next() {
		sh, err := scanShard(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

func (s *PGStore) InsertShard(ctx context.Context, sh *ShardRow) error {
	metadata, _ := json.Marshal(sh.Metadata)
	var id int64
	err := s.Pool.QueryRow(ctx,
		`INSERT INTO t_shard
		   (arcset, dataset_ref, dataset_key, seq, stripe_seq, group_no, pos,
		    partition, logical_path, file_size, type, metadata, sha256, last_check)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,$14)
		 RETURNING id`,
		sh.ArcsetID, sh.DatasetRef, sh.DatasetKey, sh.Seq, sh.StripeSeq, sh.GroupNo,
		sh.Pos, sh.Partition, sh.FilePath, sh.FileSize, sh.Type,
		string(metadata), sh.SHA256, sh.LastCheck).Scan(&id)
	if err != nil {
		return fmt.Errorf("insert shard %s: %w", sh.FilePath, err)
	}
	sh.ID = id
	return nil
}

func (s *PGStore) UpdateShardData(ctx context.Context, sh *ShardRow) error {
	metadata, _ := json.Marshal(sh.Metadata)
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_shard SET dataset_ref=$2, dataset_key=$3, seq=$4, stripe_seq=$5,
		 group_no=$6, pos=$7, partition=$8, logical_path=$9,
		 file_size=$10, type=$11, metadata=$12::jsonb, sha256=$13
		 WHERE id=$1`,
		sh.ID, sh.DatasetRef, sh.DatasetKey, sh.Seq, sh.StripeSeq, sh.GroupNo,
		sh.Pos, sh.Partition, sh.FilePath, sh.FileSize, sh.Type,
		string(metadata), sh.SHA256)
	if err != nil {
		return fmt.Errorf("update shard %s: %w", sh.FilePath, err)
	}
	return nil
}

func (s *PGStore) DeleteShard(ctx context.Context, id int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM t_shard WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete shard %d: %w", id, err)
	}
	return nil
}

func (s *PGStore) DeleteECShards(ctx context.Context, arcsetID int64, groupNo, stripeSeq int) error {
	_, err := s.Pool.Exec(ctx,
		`DELETE FROM t_shard WHERE arcset=$1 AND group_no=$2 AND stripe_seq=$3
		 AND type = 'EC'`, arcsetID, groupNo, stripeSeq)
	if err != nil {
		return fmt.Errorf("delete EC/PAD shards: %w", err)
	}
	return nil
}

func (s *PGStore) SetParityDegraded(ctx context.Context, arcsetID int64, degraded bool) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_arcset SET parity_degraded=$2 WHERE id=$1`, arcsetID, degraded)
	if err != nil {
		return fmt.Errorf("set parity_degraded: %w", err)
	}
	return nil
}

func (s *PGStore) DeleteECAndPADShards(ctx context.Context, arcsetID int64, groupNo, stripeSeq int) error {
	_, err := s.Pool.Exec(ctx,
		`DELETE FROM t_shard WHERE arcset=$1 AND group_no=$2 AND stripe_seq=$3
		 AND type IN ('EC','PAD')`, arcsetID, groupNo, stripeSeq)
	if err != nil {
		return fmt.Errorf("delete EC/PAD shards: %w", err)
	}
	return nil
}

func (s *PGStore) UpdateShardMetadata(ctx context.Context, id int64, metadata map[string]any) error {
	raw, _ := json.Marshal(metadata)
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_shard SET metadata=$2::jsonb WHERE id=$1`, id, string(raw))
	if err != nil {
		return fmt.Errorf("update shard metadata: %w", err)
	}
	return nil
}

func (s *PGStore) SetBuildPhase(ctx context.Context, arcsetID int64, phase string) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_arcset SET status='building', build_phase=$2 WHERE id=$1`,
		arcsetID, phase)
	if err != nil {
		return fmt.Errorf("set build_phase: %w", err)
	}
	return nil
}

func (s *PGStore) CompleteBuild(ctx context.Context, arcsetID int64) error {
	now := time.Now()
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_arcset SET status='completed', build_phase='none', health='ok',
		 parity_degraded=false, last_check=$2 WHERE id=$1`, arcsetID, now)
	if err != nil {
		return fmt.Errorf("complete arcset build: %w", err)
	}
	return nil
}

// MarkCompleted sets status=completed without touching health or parity state.
func (s *PGStore) MarkCompleted(ctx context.Context, arcsetID int64) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_arcset SET status='completed', build_phase='none' WHERE id=$1`,
		arcsetID)
	if err != nil {
		return fmt.Errorf("mark arcset completed: %w", err)
	}
	return nil
}

func (s *PGStore) FindShardByPath(ctx context.Context, arcsetID int64, filePath string) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx, shardSelect+` WHERE arcset=$1 AND logical_path=$2`, arcsetID, filePath))
}

// FindShardByID returns one shard scoped to an arcset.
func (s *PGStore) FindShardByID(ctx context.Context, arcsetID, shardID int64) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx, shardSelect+` WHERE arcset=$1 AND id=$2`, arcsetID, shardID))
}

// FindDataShard returns the DATA shard for one dataset-local seq.
func (s *PGStore) FindDataShard(ctx context.Context, arcsetID, datasetRef int64, seq int) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE arcset=$1 AND dataset_ref=$2 AND seq=$3 AND type='DATA'`,
		arcsetID, datasetRef, seq))
}

// FindShardByPlacement returns the shard at a partition/stripe/pos coordinate.
func (s *PGStore) FindShardByPlacement(ctx context.Context, arcsetID int64, partition, stripeSeq, pos int) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE arcset=$1 AND partition=$2 AND stripe_seq=$3 AND pos=$4`,
		arcsetID, partition, stripeSeq, pos))
}

func (s *PGStore) SetHealth(ctx context.Context, arcsetID int64, health string) error {
	_, err := s.Pool.Exec(ctx, `UPDATE t_arcset SET health=$2, last_check=now() WHERE id=$1`,
		arcsetID, health)
	if err != nil {
		return fmt.Errorf("set arcset health: %w", err)
	}
	return nil
}

func (s *PGStore) UpdateShardLastCheck(ctx context.Context, shardID int64, t time.Time) error {
	_, err := s.Pool.Exec(ctx, `UPDATE t_shard SET last_check=$2 WHERE id=$1`, shardID, t)
	if err != nil {
		return fmt.Errorf("update shard last_check: %w", err)
	}
	return nil
}
