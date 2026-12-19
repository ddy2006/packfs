package arcset

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ReplicaRow is one physical copy of a shard in PG (t_shard_replica).
type ReplicaRow struct {
	ID        int64
	ShardID   int64
	Kind      string // global / node / object
	NodeIP    *string
	Root      string
	RelPath   string // empty means logical_path
	State     string // online / offline / staging
	Priority  int
	Metadata  map[string]any
	LastCheck *time.Time
}

const replicaSelect = `SELECT id, shard, kind, node_ip, root, rel_path, state,
	priority, COALESCE(metadata,'{}'::jsonb), last_check
	FROM t_shard_replica`

func scanReplica(row pgx.Row) (*ReplicaRow, error) {
	r := &ReplicaRow{}
	var metadata []byte
	err := row.Scan(&r.ID, &r.ShardID, &r.Kind, &r.NodeIP, &r.Root,
		&r.RelPath, &r.State, &r.Priority, &metadata, &r.LastCheck)
	if err != nil {
		return nil, fmt.Errorf("scan shard replica: %w", err)
	}
	r.Metadata = map[string]any{}
	if len(metadata) > 0 {
		_ = json.Unmarshal(metadata, &r.Metadata)
	}
	return r, nil
}

// UpsertShardReplica inserts or updates one physical replica.
func (s *PGStore) UpsertShardReplica(ctx context.Context, r *ReplicaRow) error {
	if r.State == "" {
		r.State = "online"
	}
	metadata, _ := json.Marshal(r.Metadata)
	var id int64
	err := s.Pool.QueryRow(ctx,
		`INSERT INTO t_shard_replica
		   (shard, kind, node_ip, root, rel_path, state, priority, metadata, last_check)
		 VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9)
		 ON CONFLICT (shard, kind, (COALESCE(node_ip, '')), root, rel_path)
		 DO UPDATE SET state=excluded.state, priority=excluded.priority,
		               metadata=excluded.metadata, last_check=excluded.last_check
		 RETURNING id`,
		r.ShardID, r.Kind, r.NodeIP, r.Root, r.RelPath, r.State, r.Priority,
		string(metadata), r.LastCheck).Scan(&id)
	if err != nil {
		return fmt.Errorf("upsert shard replica: %w", err)
	}
	r.ID = id
	return nil
}

// ListShardReplicas returns replicas of one shard ordered by priority.
func (s *PGStore) ListShardReplicas(ctx context.Context, shardID int64) ([]*ReplicaRow, error) {
	rows, err := s.Pool.Query(ctx,
		replicaSelect+` WHERE shard=$1 ORDER BY priority, id`, shardID)
	if err != nil {
		return nil, fmt.Errorf("list shard replicas: %w", err)
	}
	defer rows.Close()

	var out []*ReplicaRow
	for rows.Next() {
		r, err := scanReplica(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListArcsetReplicas returns replicas for all shards of an arcset.
func (s *PGStore) ListArcsetReplicas(ctx context.Context, arcsetID int64) (map[int64][]*ReplicaRow, error) {
	rows, err := s.Pool.Query(ctx,
		`SELECT r.id, r.shard, r.kind, r.node_ip, r.root, r.rel_path, r.state,
		        r.priority, COALESCE(r.metadata,'{}'::jsonb), r.last_check
		 FROM t_shard_replica r
		 JOIN t_shard s ON s.id = r.shard
		 JOIN t_stripe st ON st.id = s.stripe
		 WHERE st.arcset = $1
		 ORDER BY r.shard, r.priority, r.id`, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list arcset replicas: %w", err)
	}
	defer rows.Close()

	out := map[int64][]*ReplicaRow{}
	for rows.Next() {
		r, err := scanReplica(rows)
		if err != nil {
			return nil, err
		}
		out[r.ShardID] = append(out[r.ShardID], r)
	}
	return out, rows.Err()
}

// DeleteArcsetReplicas removes every replica record for shards in one arcset.
// Finalized arcsets use canonical layout paths only.
func (s *PGStore) DeleteArcsetReplicas(ctx context.Context, arcsetID int64) (int64, error) {
	res, err := s.Pool.Exec(ctx,
		`DELETE FROM t_shard_replica r
		 USING t_shard sh, t_stripe st
		 WHERE r.shard = sh.id AND sh.stripe = st.id AND st.arcset = $1`, arcsetID)
	if err != nil {
		return 0, fmt.Errorf("delete arcset replicas: %w", err)
	}
	return res.RowsAffected(), nil
}

// DeleteShardReplicas removes all replicas of one shard.
func (s *PGStore) DeleteShardReplicas(ctx context.Context, shardID int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM t_shard_replica WHERE shard = $1`, shardID)
	if err != nil {
		return fmt.Errorf("delete shard replicas: %w", err)
	}
	return nil
}

// DeleteShardReplicasByKey removes replicas matching non-empty key fields.
func (s *PGStore) DeleteShardReplicasByKey(ctx context.Context, shardID int64, kind string, nodeIP, root string) (int64, error) {
	query := `DELETE FROM t_shard_replica WHERE shard = $1`
	args := []any{shardID}
	n := 2
	if kind != "" {
		query += fmt.Sprintf(" AND kind = $%d", n)
		args = append(args, kind)
		n++
	}
	if nodeIP != "" {
		query += fmt.Sprintf(" AND COALESCE(node_ip,'') = $%d", n)
		args = append(args, nodeIP)
		n++
	}
	if root != "" {
		query += fmt.Sprintf(" AND root = $%d", n)
		args = append(args, root)
	}
	res, err := s.Pool.Exec(ctx, query, args...)
	if err != nil {
		return 0, fmt.Errorf("delete shard replicas: %w", err)
	}
	return res.RowsAffected(), nil
}

// DeleteShardReplica removes one replica by id.
func (s *PGStore) DeleteShardReplica(ctx context.Context, id int64) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM t_shard_replica WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete shard replica: %w", err)
	}
	return nil
}
