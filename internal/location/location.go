// Package location resolves logical shards to physical replica paths.
package location

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Filter narrows a shard query.
type Filter struct {
	DatasetSeq *int
	Partition  *int
	GroupNo    *int
	StripeSeq  *int
	Pos        *int
	Type       string
}

// ReplicaPath is one resolved physical replica.
type ReplicaPath struct {
	Kind      string `json:"kind"`
	NodeIP    string `json:"node_ip,omitempty"`
	Root      string `json:"root,omitempty"`
	RelPath   string `json:"rel_path"`
	State     string `json:"state"`
	Priority  int    `json:"priority"`
	Path      string `json:"path,omitempty"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// ShardPath is one logical shard with all replicas.
type ShardPath struct {
	DatasetUID  string        `json:"dataset_uid,omitempty"`
	DatasetKey  string        `json:"dataset_key,omitempty"`
	DatasetRef  int64         `json:"dataset_ref,omitempty"`
	DatasetSeq  int           `json:"dataset_seq"`
	ArcsetID    int64         `json:"arcset_id,omitempty"`
	Type        string        `json:"type"`
	LogicalPath string        `json:"logical_path"`
	FileSize    int64         `json:"file_size"`
	Checksum    string        `json:"checksum,omitempty"`
	Partition   int           `json:"partition"`
	GroupNo     int           `json:"group_no"`
	StripeSeq   int           `json:"stripe_seq"`
	Pos         int           `json:"pos"`
	Replicas    []ReplicaPath `json:"replicas"`
}

// Available reports whether at least one online replica exists.
func (s ShardPath) Available() bool {
	for _, r := range s.Replicas {
		if r.Available {
			return true
		}
	}
	return false
}

// AnyUnavailable reports whether any shard lacks an available replica.
func AnyUnavailable(shards []ShardPath) bool {
	for _, sh := range shards {
		if !sh.Available() {
			return true
		}
	}
	return false
}

// ResolveDataset resolves DATA shards from a dataset SQLite.
func ResolveDataset(ctx context.Context, dsDBPath string, filter Filter, pool *pgxpool.Pool) ([]ShardPath, error) {
	dsDB, err := db.OpenDatasetSQLite(dsDBPath, true)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()

	dsStore := dataset.NewDatasetStore(dsDB)
	ds, err := findSingleDataset(ctx, dsStore)
	if err != nil {
		return nil, err
	}
	shardStore := shard.NewDatasetStore(dsDB)
	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("list dataset shards: %w", err)
	}
	shardRoot := metaString(ds.Metadata, "shard_root")
	if shardRoot == "" {
		shardRoot = filepath.Join(filepath.Dir(dsDBPath), "shard")
	}

	localIPs := localNodeIPs()
	var out []ShardPath
	for _, sh := range shards {
		if filter.DatasetSeq != nil && sh.Seq != *filter.DatasetSeq {
			continue
		}
		if filter.Type != "" && sh.Type != filter.Type {
			continue
		}
		sp := ShardPath{
			DatasetUID: ds.UID, DatasetKey: metaString(ds.Metadata, "dataset_key"),
			DatasetSeq: sh.Seq, Type: sh.Type, LogicalPath: sh.FilePath,
			FileSize: sh.FileSize, Checksum: sh.Checksum,
		}
		seen := map[string]bool{}
		addDatasetReplica(ctx, &sp, shardStore, sh, shardRoot, localIPs, seen)

		if !sp.Available() && pool != nil {
			_ = resolveDatasetPGFallback(ctx, pool, &sp, sh.Seq, shardRoot, localIPs, seen)
		}
		sort.SliceStable(sp.Replicas, func(i, j int) bool {
			return sp.Replicas[i].Priority < sp.Replicas[j].Priority
		})
		out = append(out, sp)
	}
	return out, nil
}

func addDatasetReplica(ctx context.Context, sp *ShardPath, store *shard.DatasetStore,
	sh *shard.Shard, shardRoot string, localIPs map[string]bool, seen map[string]bool) {
	// Local shard/ directory takes precedence.
	addDatasetPath(sp, "global", "", shardRoot, sh.FilePath, "online", 0, sh.FileSize, seen)

	replicas, err := store.ListReplicas(ctx, sh.ID)
	if err != nil {
		return
	}
	for _, r := range replicas {
		root := r.Root
		if root == "" {
			root = shardRoot
		}
		rel := r.RelPath
		if rel == "" {
			rel = sp.LogicalPath
		}
		appendDatasetReplica(sp, r.Kind, r.NodeIP, root, rel, r.State, r.Priority,
			sh.FileSize, localIPs, seen)
	}
}

// appendDatasetReplica adds one physical replica. Only global and local node
// replicas are readable by packfs; object/offline replicas and node replicas
// on other nodes are reported as NEED_STAGE.
func appendDatasetReplica(sp *ShardPath, kind, nodeIP, root, rel, state string, priority int,
	expectedSize int64, localIPs map[string]bool, seen map[string]bool) {
	key := kind + "|" + nodeIP + "|" + root + "|" + rel
	switch kind {
	case "node":
		if nodeIP != "" && !localIPs[nodeIP] {
			if seen[key] {
				return
			}
			seen[key] = true
			sp.Replicas = append(sp.Replicas, ReplicaPath{
				Kind: kind, NodeIP: nodeIP, Root: root, RelPath: rel,
				State: state, Priority: priority,
				Reason: "NEED_STAGE: shard is on another node",
			})
			return
		}
	case "object", "offline":
		if seen[key] {
			return
		}
		seen[key] = true
		sp.Replicas = append(sp.Replicas, ReplicaPath{
			Kind: kind, Root: root, RelPath: rel,
			State: state, Priority: priority,
			Reason: "NEED_STAGE: " + kind + " replica is managed downstream",
		})
		return
	}
	addDatasetPath(sp, kind, nodeIP, root, rel, state, priority, expectedSize, seen)
}

func addDatasetPath(sp *ShardPath, kind, nodeIP, root, rel, state string, priority int,
	expectedSize int64, seen map[string]bool) {
	path := filepath.Join(root, rel)
	if seen[path] {
		return
	}
	seen[path] = true
	r := ReplicaPath{Kind: kind, NodeIP: nodeIP, Root: root, RelPath: rel,
		State: state, Priority: priority, Path: path}
	markAvailable(&r, expectedSize)
	sp.Replicas = append(sp.Replicas, r)
}

func resolveDatasetPGFallback(ctx context.Context, pool *pgxpool.Pool, sp *ShardPath,
	seq int, shardRoot string, localIPs map[string]bool, seen map[string]bool) error {
	store := arcset.NewPGStore(pool)
	rel, ref, err := store.FindRelationByDatasetUID(ctx, sp.DatasetUID)
	if err != nil || rel == nil {
		return err
	}
	rows, err := store.ListShards(ctx, rel.ArcsetID)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Type != "DATA" || row.DatasetRef == nil || row.Seq == nil {
			continue
		}
		if *row.DatasetRef != ref.ID || *row.Seq != seq {
			continue
		}
		replicas, err := store.ListShardReplicas(ctx, row.ID)
		if err != nil {
			return err
		}
		for _, r := range replicas {
			root := r.Root
			if root == "" {
				root = shardRoot
			}
			relPath := r.RelPath
			if relPath == "" {
				relPath = row.FilePath
			}
			nodeIP := ""
			if r.NodeIP != nil {
				nodeIP = *r.NodeIP
			}
			appendDatasetReplica(sp, r.Kind, nodeIP, root, relPath, r.State,
				r.Priority, row.FileSize, localIPs, seen)
		}
	}
	return nil
}

// ResolveArcset resolves shards from PG using arcset replicas only.
func ResolveArcset(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, filter Filter) ([]ShardPath, error) {
	store := arcset.NewPGStore(pool)
	a, err := store.FindByID(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	rows, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	replicas, err := store.ListArcsetReplicas(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	defaultRoot := arcsetRoot(a)
	localIPs := localNodeIPs()

	var out []ShardPath
	for _, row := range rows {
		if filter.Type != "" && row.Type != filter.Type {
			continue
		}
		if filter.DatasetSeq != nil && (row.Seq == nil || *row.Seq != *filter.DatasetSeq) {
			continue
		}
		if filter.Partition != nil && (row.Partition == nil || *row.Partition != *filter.Partition) {
			continue
		}
		if filter.GroupNo != nil && (row.GroupNo == nil || *row.GroupNo != *filter.GroupNo) {
			continue
		}
		if filter.StripeSeq != nil && (row.StripeSeq == nil || *row.StripeSeq != *filter.StripeSeq) {
			continue
		}
		if filter.Pos != nil && (row.Pos == nil || *row.Pos != *filter.Pos) {
			continue
		}
		sp := ShardPath{ArcsetID: arcsetID, Type: row.Type, LogicalPath: row.FilePath,
			FileSize: row.FileSize}
		if row.DatasetRef != nil {
			sp.DatasetRef = *row.DatasetRef
		}
		if row.DatasetKey != nil {
			sp.DatasetKey = *row.DatasetKey
		}
		if row.Seq != nil {
			sp.DatasetSeq = *row.Seq
		}
		if row.Partition != nil {
			sp.Partition = *row.Partition
		}
		if row.GroupNo != nil {
			sp.GroupNo = *row.GroupNo
		}
		if row.StripeSeq != nil {
			sp.StripeSeq = *row.StripeSeq
		}
		if row.Pos != nil {
			sp.Pos = *row.Pos
		}
		if row.Checksum != nil {
			sp.Checksum = *row.Checksum
		}
		for _, r := range replicas[row.ID] {
			root := r.Root
			if root == "" {
				root = defaultRoot
			}
			rel := r.RelPath
			if rel == "" {
				rel = row.FilePath
			}
			rp := ReplicaPath{Kind: r.Kind, Root: root, RelPath: rel,
				State: r.State, Priority: r.Priority, Path: filepath.Join(root, rel)}
			if r.NodeIP != nil {
				rp.NodeIP = *r.NodeIP
			}
			switch r.Kind {
			case "node":
				if !localIPs[rp.NodeIP] {
					rp.Reason = "NEED_STAGE: shard is on another node"
					sp.Replicas = append(sp.Replicas, rp)
					continue
				}
			case "object", "offline":
				rp.Reason = "NEED_STAGE: " + r.Kind + " replica is managed downstream"
				sp.Replicas = append(sp.Replicas, rp)
				continue
			}
			markAvailable(&rp, row.FileSize)
			sp.Replicas = append(sp.Replicas, rp)
		}
		sort.SliceStable(sp.Replicas, func(i, j int) bool {
			return sp.Replicas[i].Priority < sp.Replicas[j].Priority
		})
		out = append(out, sp)
	}
	return out, nil
}

func markAvailable(r *ReplicaPath, expectedSize int64) {
	if r.State != "online" {
		r.Reason = "replica state is " + r.State
		return
	}
	info, err := os.Stat(r.Path)
	if err != nil {
		r.Reason = err.Error()
		return
	}
	if info.IsDir() {
		r.Reason = "path is a directory"
		return
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		r.Reason = fmt.Sprintf("size mismatch: expected %d got %d", expectedSize, info.Size())
		return
	}
	r.Available = true
}

func findSingleDataset(ctx context.Context, store *dataset.DatasetStore) (*dataset.Dataset, error) {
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

func arcsetRoot(a *arcset.Arcset) string {
	if a == nil {
		return ""
	}
	if root := metaString(a.Metadata, "default_root"); root != "" {
		return root
	}
	return a.CurrentPath
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func localNodeIPs() map[string]bool {
	// PACKFS_NODE_IP can override or supplement interface addresses.
	out := map[string]bool{}
	if v := os.Getenv("PACKFS_NODE_IP"); v != "" {
		for _, p := range strings.Split(v, ",") {
			out[strings.TrimSpace(p)] = true
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil {
			out[ip.String()] = true
		}
	}
	return out
}
