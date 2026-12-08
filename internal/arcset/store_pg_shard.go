package arcset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ShardRow is one row of t_shard joined with its owning stripe.
type ShardRow struct {
	ID         int64
	StripeID   int64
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

const shardSelect = `SELECT sh.id, st.arcset, sh.stripe, sh.dataset_ref, sh.dataset_key,
	sh.seq, st.stripe_seq, st.group_no, sh.pos, sh.partition, sh.logical_path,
	sh.file_size, sh.type, COALESCE(sh.metadata,'{}'::jsonb), sh.sha256, sh.last_check
	FROM t_shard sh
	JOIN t_stripe st ON st.id = sh.stripe`

func scanShard(row pgx.Row) (*ShardRow, error) {
	sh := &ShardRow{}
	var metadata []byte
	err := row.Scan(&sh.ID, &sh.ArcsetID, &sh.StripeID, &sh.DatasetRef, &sh.DatasetKey,
		&sh.Seq, &sh.StripeSeq, &sh.GroupNo, &sh.Pos, &sh.Partition, &sh.FilePath,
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
	rows, err := s.Pool.Query(ctx,
		shardSelect+` WHERE st.arcset = $1 ORDER BY sh.id`, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list shards: %w", err)
	}
	defer rows.Close()
	return scanShardRows(rows)
}

// ListStripeShards returns all shards of one stripe ordered by position.
func (s *PGStore) ListStripeShards(ctx context.Context, stripeID int64) ([]*ShardRow, error) {
	rows, err := s.Pool.Query(ctx,
		shardSelect+` WHERE sh.stripe = $1 ORDER BY sh.pos`, stripeID)
	if err != nil {
		return nil, fmt.Errorf("list stripe shards: %w", err)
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
	where := "st.arcset = $1"
	args := []any{arcsetID}
	add := func(column string, v any) {
		args = append(args, v)
		where += fmt.Sprintf(" AND %s = $%d", column, len(args))
	}
	if filter.Type != "" {
		add("sh.type", filter.Type)
	}
	if filter.GroupNo != nil {
		add("st.group_no", *filter.GroupNo)
	}
	if filter.StripeSeq != nil {
		add("st.stripe_seq", *filter.StripeSeq)
	}
	if filter.Pos != nil {
		add("sh.pos", *filter.Pos)
	}

	var total int
	if err := s.Pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM t_shard sh JOIN t_stripe st ON st.id = sh.stripe WHERE `+where,
		args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count shards: %w", err)
	}
	pageArgs := append(append([]any{}, args...), limit, offset)
	query := shardSelect + ` WHERE ` + where +
		fmt.Sprintf(` ORDER BY sh.id LIMIT $%d OFFSET $%d`, len(pageArgs)-1, len(pageArgs))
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

// InsertShard inserts one shard. When sh.StripeID is zero, the stripe is
// created or reused from ArcsetID/GroupNo/StripeSeq.
func (s *PGStore) InsertShard(ctx context.Context, sh *ShardRow) error {
	if err := s.resolveStripe(ctx, sh); err != nil {
		return err
	}
	if sh.Partition == nil || sh.Pos == nil {
		return fmt.Errorf("shard %s requires partition and pos", sh.FilePath)
	}
	metadata, _ := json.Marshal(sh.Metadata)
	var id int64
	err := s.Pool.QueryRow(ctx,
		`INSERT INTO t_shard
		   (stripe, dataset_ref, dataset_key, seq, type, logical_path, file_size,
		    sha256, metadata, partition, pos, last_check)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12)
		 RETURNING id`,
		sh.StripeID, sh.DatasetRef, sh.DatasetKey, sh.Seq, sh.Type, sh.FilePath,
		sh.FileSize, sh.SHA256, string(metadata), *sh.Partition, *sh.Pos,
		sh.LastCheck).Scan(&id)
	if err != nil {
		return fmt.Errorf("insert shard %s: %w", sh.FilePath, err)
	}
	sh.ID = id
	return nil
}

func (s *PGStore) UpdateShardData(ctx context.Context, sh *ShardRow) error {
	if err := s.resolveStripe(ctx, sh); err != nil {
		return err
	}
	if sh.Partition == nil || sh.Pos == nil {
		return fmt.Errorf("shard %s requires partition and pos", sh.FilePath)
	}
	metadata, _ := json.Marshal(sh.Metadata)
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_shard SET stripe=$2, dataset_ref=$3, dataset_key=$4, seq=$5,
		 type=$6, logical_path=$7, file_size=$8, sha256=$9, metadata=$10::jsonb,
		 partition=$11, pos=$12
		 WHERE id=$1`,
		sh.ID, sh.StripeID, sh.DatasetRef, sh.DatasetKey, sh.Seq,
		sh.Type, sh.FilePath, sh.FileSize, sh.SHA256, string(metadata),
		*sh.Partition, *sh.Pos)
	if err != nil {
		return fmt.Errorf("update shard %s: %w", sh.FilePath, err)
	}
	return nil
}

func (s *PGStore) resolveStripe(ctx context.Context, sh *ShardRow) error {
	if sh.StripeID != 0 {
		return nil
	}
	if sh.ArcsetID == 0 || sh.GroupNo == nil || sh.StripeSeq == nil {
		return fmt.Errorf("shard %s has no stripe", sh.FilePath)
	}
	st, err := s.EnsureStripe(ctx, sh.ArcsetID, *sh.GroupNo, *sh.StripeSeq)
	if err != nil {
		return err
	}
	sh.StripeID = st.ID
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
	st, err := s.FindStripe(ctx, arcsetID, groupNo, stripeSeq)
	if err != nil {
		return err
	}
	if st == nil {
		return nil
	}
	n, err := s.DeleteECShardsForStripe(ctx, st.ID)
	if err != nil {
		return err
	}
	if n > 0 || st.ECState == "ready" || st.ECState == "stale" {
		return s.MarkStripeStale(ctx, st.ID)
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

// MarkCompleted sets status=completed without touching health.
func (s *PGStore) MarkCompleted(ctx context.Context, arcsetID int64) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_arcset SET status='completed' WHERE id=$1`, arcsetID)
	if err != nil {
		return fmt.Errorf("mark arcset completed: %w", err)
	}
	return nil
}

func (s *PGStore) FindShardByPath(ctx context.Context, arcsetID int64, filePath string) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE st.arcset=$1 AND sh.logical_path=$2`, arcsetID, filePath))
}

// FindShardByID returns one shard scoped to an arcset.
func (s *PGStore) FindShardByID(ctx context.Context, arcsetID, shardID int64) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE st.arcset=$1 AND sh.id=$2`, arcsetID, shardID))
}

// FindDataShard returns the DATA shard for one dataset-local seq.
func (s *PGStore) FindDataShard(ctx context.Context, arcsetID, datasetRef int64, seq int) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE st.arcset=$1 AND sh.dataset_ref=$2 AND sh.seq=$3 AND sh.type='DATA'`,
		arcsetID, datasetRef, seq))
}

// FindShardByPlacement returns the shard at a stripe/pos coordinate.
func (s *PGStore) FindShardByPlacement(ctx context.Context, arcsetID int64, partition, stripeSeq, pos int) (*ShardRow, error) {
	return scanShard(s.Pool.QueryRow(ctx,
		shardSelect+` WHERE st.arcset=$1 AND sh.partition=$2 AND st.stripe_seq=$3 AND sh.pos=$4`,
		arcsetID, partition, stripeSeq, pos))
}

// SumFileSizeByPartition returns the bytes already recorded in one partition
// across all shard types.
func (s *PGStore) SumFileSizeByPartition(ctx context.Context, arcsetID int64, partition int) (int64, error) {
	var used int64
	err := s.Pool.QueryRow(ctx,
		`SELECT COALESCE(SUM(sh.file_size),0)
		 FROM t_shard sh JOIN t_stripe st ON st.id = sh.stripe
		 WHERE st.arcset = $1 AND sh.partition = $2`,
		arcsetID, partition).Scan(&used)
	if err != nil {
		return 0, fmt.Errorf("sum partition %d usage: %w", partition, err)
	}
	return used, nil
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
