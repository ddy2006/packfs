package arcsetops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReleaseDiskOptions controls which disk replicas of an arcset are released.
type ReleaseDiskOptions struct {
	Partition *int
	Kind      string // optional filter: global or node
	DryRun    bool
}

// ReleaseDiskResult summarizes a disk-replica release operation.
type ReleaseDiskResult struct {
	ArcsetID        int64 `json:"arcset_id"`
	Partition       *int  `json:"partition,omitempty"`
	Shards          int   `json:"shards"`
	FilesDeleted    int   `json:"files_deleted"`
	BytesFreed      int64 `json:"bytes_freed"`
	ReplicasRemoved int64 `json:"replicas_removed"`
	Skipped         int   `json:"skipped"`
	DryRun          bool  `json:"dry_run"`
}

// ReleaseDisk deletes disk (global/node) replicas of arcset shards after they
// have been safely copied to tape. Object-storage replicas are never touched.
func ReleaseDisk(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, opts ReleaseDiskOptions) (*ReleaseDiskResult, error) {
	if arcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	if opts.Kind != "" && opts.Kind != "global" && opts.Kind != "node" {
		return nil, fmt.Errorf("unsupported replica kind %q: only global/node disk replicas can be released", opts.Kind)
	}
	store := arcset.NewPGStore(pool)
	rows, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list arcset shards: %w", err)
	}
	shards, err := location.ResolveArcset(ctx, pool, arcsetID, location.Filter{Partition: opts.Partition})
	if err != nil {
		return nil, fmt.Errorf("resolve arcset replicas: %w", err)
	}
	shardIDByKey := make(map[string]int64, len(rows))
	for _, row := range rows {
		shardIDByKey[shardKey(row.Type, derefInt(row.GroupNo), derefInt(row.StripeSeq), derefInt(row.Pos))] = row.ID
	}

	res := &ReleaseDiskResult{ArcsetID: arcsetID, Partition: opts.Partition, DryRun: opts.DryRun}
	deletedPaths := map[string]bool{}
	for _, sh := range shards {
		res.Shards++
		shardID := shardIDByKey[shardKey(sh.Type, sh.GroupNo, sh.StripeSeq, sh.Pos)]
		for _, rep := range sh.Replicas {
			if rep.Kind != "global" && rep.Kind != "node" {
				res.Skipped++
				continue
			}
			if opts.Kind != "" && rep.Kind != opts.Kind {
				continue
			}
			if rep.State != "" && rep.State != "online" {
				res.Skipped++
				continue
			}
			if rep.Root == "" || rep.Path == "" || !pathWithinRoot(rep.Root, rep.Path) {
				res.Skipped++
				continue
			}
			if !deletedPaths[rep.Path] {
				info, statErr := os.Stat(rep.Path)
				if statErr == nil {
					if info.IsDir() {
						res.Skipped++
						continue
					}
					if !opts.DryRun {
						if err := os.Remove(rep.Path); err != nil {
							return res, fmt.Errorf("remove disk replica %s: %w", rep.Path, err)
						}
					}
					deletedPaths[rep.Path] = true
					res.FilesDeleted++
					res.BytesFreed += info.Size()
				} else if !os.IsNotExist(statErr) {
					return res, fmt.Errorf("stat disk replica %s: %w", rep.Path, statErr)
				}
			}
			if shardID > 0 {
				n, err := deleteReplicaRows(ctx, pool, shardID, rep.Kind, rep.NodeIP, rep.Root, rep.RelPath, sh.LogicalPath, opts.DryRun)
				if err != nil {
					return res, err
				}
				res.ReplicasRemoved += n
			}
		}
	}
	return res, nil
}

func deleteReplicaRows(ctx context.Context, pool *pgxpool.Pool, shardID int64, kind, nodeIP, root, relPath, logicalPath string, dryRun bool) (int64, error) {
	if dryRun {
		var n int64
		if err := pool.QueryRow(ctx,
			`SELECT COUNT(*) FROM t_shard_replica
			 WHERE shard = $1 AND kind = $2 AND COALESCE(node_ip, '') = $3 AND root = $4
			   AND (rel_path = $5 OR (rel_path = '' AND $5 = $6))`,
			shardID, kind, nodeIP, root, relPath, logicalPath).Scan(&n); err != nil {
			return 0, fmt.Errorf("count replicas: %w", err)
		}
		return n, nil
	}
	tag, err := pool.Exec(ctx,
		`DELETE FROM t_shard_replica
		 WHERE shard = $1 AND kind = $2 AND COALESCE(node_ip, '') = $3 AND root = $4
		   AND (rel_path = $5 OR (rel_path = '' AND $5 = $6))`,
		shardID, kind, nodeIP, root, relPath, logicalPath)
	if err != nil {
		return 0, fmt.Errorf("delete replicas: %w", err)
	}
	return tag.RowsAffected(), nil
}

func shardKey(typ string, group, stripe, pos int) string {
	return fmt.Sprintf("%s|%d|%d|%d", typ, group, stripe, pos)
}

func derefInt(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func pathWithinRoot(root, path string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
