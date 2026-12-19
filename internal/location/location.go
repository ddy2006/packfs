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

const (
	// KindGlobal is a POSIX-visible global filesystem location.
	KindGlobal = "global"
	// KindNode is a node-local POSIX filesystem location.
	KindNode = "node"
	// KindObject is an object-storage location mapped to a POSIX path or
	// materialized through staging.
	KindObject = "object"

	// canonicalPriority keeps synthesized canonical fallbacks after explicit
	// build/extra replica records while preserving their relative order.
	canonicalPriority = 1 << 30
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

type pgDatasetArcset struct {
	root            string
	objectRoot      string
	rowsBySeq       map[int]*arcset.ShardRow
	replicasByShard map[int64][]*arcset.ReplicaRow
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
	objectRoot := datasetObjectRoot(ds.Metadata)

	var pgArc *pgDatasetArcset
	if pool != nil {
		pgArc, err = loadDatasetPGArcset(ctx, pool, ds.UID)
		if err != nil {
			// Dataset-scope resolution must stay usable from local/canonical
			// locations even when the optional PG metadata lookup fails.
			pgArc = nil
		}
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

		// SQLite replica records are build-stage metadata only. Finalized
		// datasets ignore any residual rows in the frozen database.
		if ds.Status == "building" {
			replicas, err := shardStore.ListReplicas(ctx, sh.ID)
			if err != nil {
				return nil, fmt.Errorf("list dataset replicas: %w", err)
			}
			for _, r := range replicas {
				if !supportedKind(r.Kind) {
					continue
				}
				root := r.Root
				if root == "" {
					root = shardRoot
				}
				rel := r.RelPath
				if rel == "" {
					rel = sh.FilePath
				}
				appendReplica(&sp, r.Kind, r.NodeIP, root, rel, r.State, r.Priority,
					sh.FileSize, localIPs, seen)
			}
		}

		var pgRow *arcset.ShardRow
		if pgArc != nil {
			pgRow = pgArc.rowsBySeq[sh.Seq]
			if pgRow != nil {
				for _, r := range pgArc.replicasByShard[pgRow.ID] {
					if !supportedKind(r.Kind) {
						continue
					}
					nodeIP := ""
					if r.NodeIP != nil {
						nodeIP = *r.NodeIP
					}
					root := r.Root
					if root == "" {
						root = pgArc.root
					}
					rel := r.RelPath
					if rel == "" {
						rel = pgRow.FilePath
					}
					appendReplica(&sp, r.Kind, nodeIP, root, rel, r.State, r.Priority,
						pgRow.FileSize, localIPs, seen)
				}
			}
		}

		if !sp.Available() {
			prio := canonicalPriority
			var first ReplicaPath
			attempted := false
			try := func(kind, root, rel string, size int64) bool {
				if root == "" || rel == "" {
					return false
				}
				r, ok := canonicalReplica(kind, root, rel, size, prio)
				prio++
				return considerCanonical(&sp, r, ok, &first, &attempted, seen)
			}
			// Global filesystem canonical locations take precedence over
			// object-storage canonical locations.
			if !try(KindGlobal, shardRoot, sh.FilePath, sh.FileSize) &&
				!(pgArc != nil && pgRow != nil && try(KindGlobal, pgArc.root, pgRow.FilePath, pgRow.FileSize)) &&
				!try(KindObject, objectRoot, sh.FilePath, sh.FileSize) &&
				!(pgArc != nil && pgRow != nil && try(KindObject, pgArc.objectRoot, pgRow.FilePath, pgRow.FileSize)) {
				finishCanonicalFallback(&sp, first, attempted, prio)
			}
		}

		sort.SliceStable(sp.Replicas, func(i, j int) bool {
			return sp.Replicas[i].Priority < sp.Replicas[j].Priority
		})
		out = append(out, sp)
	}
	return out, nil
}

// ResolveArcset resolves shards from PG using explicit replicas and canonical
// fallbacks. Object storage is preferred only after global file candidates.
func ResolveArcset(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, filter Filter) ([]ShardPath, error) {
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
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
	relations, err := store.ListRelations(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	relationsByRef := make(map[int64]arcset.RelationDatasetRow, len(relations))
	for _, rel := range relations {
		relationsByRef[rel.DatasetRef] = rel
	}
	defaultRoot := arcsetRoot(a)
	objectRoot := arcsetObjectRoot(a)
	localIPs := localNodeIPs()

	datasetBundles := map[int64]*datasetCanonicalIndex{}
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
			if rel, ok := relationsByRef[*row.DatasetRef]; ok {
				sp.DatasetUID = rel.UID
			}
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

		seen := map[string]bool{}
		for _, r := range replicas[row.ID] {
			if !supportedKind(r.Kind) {
				continue
			}
			root := r.Root
			if root == "" {
				root = defaultRoot
			}
			rel := r.RelPath
			if rel == "" {
				rel = row.FilePath
			}
			nodeIP := ""
			if r.NodeIP != nil {
				nodeIP = *r.NodeIP
			}
			appendReplica(&sp, r.Kind, nodeIP, root, rel, r.State, r.Priority,
				row.FileSize, localIPs, seen)
		}

		if !sp.Available() {
			prio := canonicalPriority
			var first ReplicaPath
			attempted := false
			try := func(kind, root, rel string, size int64) bool {
				if root == "" || rel == "" {
					return false
				}
				r, ok := canonicalReplica(kind, root, rel, size, prio)
				prio++
				return considerCanonical(&sp, r, ok, &first, &attempted, seen)
			}
			var dsCanonical *datasetCanonical
			loadedDataset := false
			loadDataset := func() *datasetCanonical {
				if !loadedDataset {
					loadedDataset = true
					dsCanonical = datasetCanonicalFallback(ctx, relationsByRef, datasetBundles,
						row.DatasetRef, row.Type, row.Seq)
				}
				return dsCanonical
			}
			// Global filesystem canonical locations first: arcset layout,
			// then DATA fallback to the dataset canonical shard path.
			if !try(KindGlobal, defaultRoot, row.FilePath, row.FileSize) &&
				!(func() bool {
					d := loadDataset()
					return d != nil && try(KindGlobal, d.globalRoot, d.logicalPath, d.fileSize)
				})() &&
				!try(KindObject, objectRoot, row.FilePath, row.FileSize) &&
				!(func() bool {
					d := loadDataset()
					return d != nil && try(KindObject, d.objectRoot, d.logicalPath, d.fileSize)
				})() {
				finishCanonicalFallback(&sp, first, attempted, prio)
			}
		}

		sort.SliceStable(sp.Replicas, func(i, j int) bool {
			return sp.Replicas[i].Priority < sp.Replicas[j].Priority
		})
		out = append(out, sp)
	}
	return out, nil
}

func loadDatasetPGArcset(ctx context.Context, pool *pgxpool.Pool, datasetUID string) (*pgDatasetArcset, error) {
	store := arcset.NewPGStore(pool)
	rel, _, err := store.FindRelationByDatasetUID(ctx, datasetUID)
	if err != nil {
		return nil, err
	}
	if rel == nil {
		return nil, nil
	}
	a, err := store.FindByIDBasic(ctx, rel.ArcsetID)
	if err != nil {
		return nil, err
	}
	rows, err := store.ListShards(ctx, rel.ArcsetID)
	if err != nil {
		return nil, err
	}
	replicas, err := store.ListArcsetReplicas(ctx, rel.ArcsetID)
	if err != nil {
		return nil, err
	}
	rowsBySeq := map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.Type != "DATA" || row.DatasetRef == nil || row.Seq == nil {
			continue
		}
		if *row.DatasetRef != rel.DatasetRef {
			continue
		}
		rowsBySeq[*row.Seq] = row
	}
	return &pgDatasetArcset{
		root:            arcsetRoot(a),
		objectRoot:      arcsetObjectRoot(a),
		rowsBySeq:       rowsBySeq,
		replicasByShard: replicas,
	}, nil
}

type datasetCanonical struct {
	globalRoot  string
	objectRoot  string
	logicalPath string
	fileSize    int64
}

type datasetCanonicalIndex struct {
	globalRoot   string
	objectRoot   string
	logicalBySeq map[int]string
	sizeBySeq    map[int]int64
}

func datasetCanonicalFallback(ctx context.Context,
	relations map[int64]arcset.RelationDatasetRow, cache map[int64]*datasetCanonicalIndex,
	datasetRef *int64, rowType string, seq *int) *datasetCanonical {
	if rowType != "DATA" || datasetRef == nil || seq == nil {
		return nil
	}
	c, ok := cache[*datasetRef]
	if !ok {
		rel, found := relations[*datasetRef]
		if !found {
			cache[*datasetRef] = nil
			return nil
		}
		var err error
		c, err = loadDatasetCanonical(ctx, &rel)
		if err != nil {
			cache[*datasetRef] = nil
			return nil
		}
		cache[*datasetRef] = c
	}
	if c == nil {
		return nil
	}
	logicalPath, ok := c.logicalBySeq[*seq]
	if !ok {
		return nil
	}
	return &datasetCanonical{
		globalRoot:  c.globalRoot,
		objectRoot:  c.objectRoot,
		logicalPath: logicalPath,
		fileSize:    c.sizeBySeq[*seq],
	}
}

func loadDatasetCanonical(ctx context.Context, rel *arcset.RelationDatasetRow) (*datasetCanonicalIndex, error) {
	dsDB, err := db.OpenDatasetSQLite(rel.SQLitePath, true)
	if err != nil {
		return nil, err
	}
	defer dsDB.Close()
	ds, err := dataset.NewDatasetStore(dsDB).FindByUID(ctx, rel.UID)
	if err != nil {
		return nil, err
	}
	shards, err := shard.NewDatasetStore(dsDB).FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, err
	}
	globalRoot := metaString(ds.Metadata, "shard_root")
	if globalRoot == "" {
		globalRoot = filepath.Join(filepath.Dir(rel.SQLitePath), "shard")
	}
	out := &datasetCanonicalIndex{
		globalRoot:   globalRoot,
		objectRoot:   datasetObjectRoot(ds.Metadata),
		logicalBySeq: make(map[int]string, len(shards)),
		sizeBySeq:    make(map[int]int64, len(shards)),
	}
	for _, sh := range shards {
		out.logicalBySeq[sh.Seq] = sh.FilePath
		out.sizeBySeq[sh.Seq] = sh.FileSize
	}
	return out, nil
}

func appendReplica(sp *ShardPath, kind, nodeIP, root, rel, state string, priority int,
	expectedSize int64, localIPs map[string]bool, seen map[string]bool) {
	if !supportedKind(kind) {
		return
	}
	key := kind + "|" + nodeIP + "|" + root + "|" + rel
	if seen[key] {
		return
	}
	seen[key] = true
	if kind == KindNode && nodeIP != "" && !localIPs[nodeIP] {
		sp.Replicas = append(sp.Replicas, ReplicaPath{
			Kind: kind, NodeIP: nodeIP, Root: root, RelPath: rel,
			State: state, Priority: priority,
			Reason: "NEED_STAGE: shard is on another node",
		})
		return
	}
	if kind == KindObject && isObjectURI(root) {
		sp.Replicas = append(sp.Replicas, ReplicaPath{
			Kind: kind, Root: root, RelPath: rel,
			State: state, Priority: priority,
			Reason: "NEED_STAGE: object location requires file mapping or staging",
		})
		return
	}
	path := filepath.Join(root, rel)
	r := ReplicaPath{Kind: kind, NodeIP: nodeIP, Root: root, RelPath: rel,
		State: state, Priority: priority, Path: path}
	markAvailable(&r, expectedSize)
	sp.Replicas = append(sp.Replicas, r)
}

func canonicalReplica(kind, root, rel string, expectedSize int64, priority int) (ReplicaPath, bool) {
	if !supportedKind(kind) || root == "" || rel == "" {
		return ReplicaPath{}, false
	}
	if kind == KindObject && isObjectURI(root) {
		return ReplicaPath{
			Kind: kind, Root: root, RelPath: rel, State: "online", Priority: priority,
			Reason: "NEED_STAGE: object location requires file mapping or staging",
		}, false
	}
	path := filepath.Join(root, rel)
	r := ReplicaPath{Kind: kind, Root: root, RelPath: rel,
		State: "online", Priority: priority, Path: path}
	markAvailable(&r, expectedSize)
	if !r.Available {
		detail := r.Reason
		if detail == "" {
			detail = "not available"
		}
		r.Reason = "NEED_STAGE: canonical " + kind + " replica unavailable: " + detail
	}
	return r, r.Available
}

func considerCanonical(sp *ShardPath, r ReplicaPath, available bool,
	first *ReplicaPath, attempted *bool, seen map[string]bool) bool {
	if !*attempted {
		*first = r
		*attempted = true
	}
	if !available {
		return false
	}
	key := "canonical|" + r.Kind + "|" + r.Root + "|" + r.RelPath
	if seen[key] {
		return false
	}
	seen[key] = true
	sp.Replicas = append(sp.Replicas, r)
	return true
}

func finishCanonicalFallback(sp *ShardPath, first ReplicaPath, attempted bool, priority int) {
	if sp.Available() {
		return
	}
	if !attempted {
		appendNeedStage(sp, priority, "NEED_STAGE: no canonical shard location")
		return
	}
	sp.Replicas = append(sp.Replicas, first)
}

func appendNeedStage(sp *ShardPath, priority int, reason string) {
	sp.Replicas = append(sp.Replicas, ReplicaPath{
		Kind: KindGlobal, State: "online", Priority: priority, Reason: reason,
	})
}

func supportedKind(kind string) bool {
	return kind == KindGlobal || kind == KindNode || kind == KindObject
}

func isObjectURI(root string) bool {
	return strings.Contains(root, "://")
}

func datasetObjectRoot(meta map[string]any) string {
	if root := metaString(meta, "shard_object_root"); root != "" {
		return root
	}
	return metaString(meta, "object_root")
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

func arcsetObjectRoot(a *arcset.Arcset) string {
	if a == nil {
		return ""
	}
	if root := metaString(a.Metadata, "object_root"); root != "" {
		return root
	}
	return metaString(a.Metadata, "shard_object_root")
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
