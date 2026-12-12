// Package builddata places dataset DATA shards into arcset logical slots.
package builddata

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options selects the arcset and optionally one dataset/shard.
type Options struct {
	ArcsetID   int64
	DatasetUID string
	DatasetSeq *int // optional: only import one dataset-local shard
}

// BuildData records DATA shard placement for every packed shard in the
// selected datasets. It is used by tests and batch callers; the CLI/API use
// ImportShard for one shard at a time.
func BuildData(ctx context.Context, pool *pgxpool.Pool, opts Options) (int, error) {
	im, err := NewImporter(ctx, pool, opts.ArcsetID)
	if err != nil {
		return 0, err
	}
	if opts.DatasetUID != "" {
		if _, ok := im.byUID[opts.DatasetUID]; !ok {
			return 0, fmt.Errorf("dataset %s is not registered in arcset %d",
				opts.DatasetUID, im.a.ID)
		}
	}

	built := 0
	for _, rel := range im.relations {
		if opts.DatasetUID != "" && rel.UID != opts.DatasetUID {
			continue
		}
		n, err := im.importDataset(ctx, rel, opts.DatasetSeq, false)
		if err != nil {
			return built, err
		}
		built += n
	}
	return built, nil
}

// Importer resolves logical DATA positions for one arcset without loading the
// complete shard/stripe placement into memory.
type Importer struct {
	store *arcset.PGStore
	a     *arcset.Arcset

	k, m            int
	groupCount      int
	stripesPerGroup int64
	shardMaxBytes   int64
	partitionWidth  int
	seqWidth        int
	layout          string

	relations  []arcset.RelationDatasetRow
	byUID      map[string]arcset.RelationDatasetRow
	baseOrder  map[string]int64
	shardCount map[string]int64
}

// NewImporter loads arcset metadata and dataset relations once. It does not
// list shards or stripes; each ImportShard queries only its target stripe.
func NewImporter(ctx context.Context, pool *pgxpool.Pool, arcsetID int64) (*Importer, error) {
	if arcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	if a.Status != "building" {
		return nil, fmt.Errorf("arcset must be building, got %s", a.Status)
	}
	if a.Health != "ok" {
		return nil, fmt.Errorf("arcset health is %s", a.Health)
	}
	k, m, err := parseEC(a.Metadata)
	if err != nil {
		return nil, err
	}
	groupCount := metaInt(a.Metadata, "group_count")
	if groupCount <= 0 {
		groupCount = 1
	}
	stripesPerGroup := metaInt64(a.Metadata, "stripes_per_group")
	if stripesPerGroup <= 0 {
		return nil, fmt.Errorf("arcset %d metadata is missing stripes_per_group", a.ID)
	}
	shardMaxBytes := metaInt64(a.Metadata, "shard_max_bytes")
	if shardMaxBytes <= 0 {
		return nil, fmt.Errorf("arcset %d metadata is missing shard_max_bytes", a.ID)
	}
	if capacity := metaInt64(a.Metadata, "partition_capacity"); capacity <= 0 {
		return nil, fmt.Errorf("arcset %d metadata is missing partition_capacity", a.ID)
	}
	layout := metaString(a.Metadata, "layout")
	if layout == "" {
		layout = "raid3"
	}
	partitionWidth := metaInt(a.Metadata, "partition_width")
	if partitionWidth == 0 {
		partitionWidth = 2
	}
	seqWidth := metaInt(a.Metadata, "seq_width")
	if seqWidth == 0 {
		seqWidth = 3
	}

	relations, err := store.ListRelations(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list relations: %w", err)
	}
	im := &Importer{
		store: store, a: a,
		k: k, m: m,
		groupCount: groupCount, stripesPerGroup: stripesPerGroup,
		shardMaxBytes:  shardMaxBytes,
		partitionWidth: partitionWidth, seqWidth: seqWidth,
		layout:     layout,
		relations:  relations,
		byUID:      make(map[string]arcset.RelationDatasetRow, len(relations)),
		baseOrder:  make(map[string]int64, len(relations)),
		shardCount: make(map[string]int64, len(relations)),
	}
	var base int64
	for _, rel := range relations {
		count := metaInt64(rel.Metadata, "shard_count")
		if count <= 0 {
			return nil, fmt.Errorf("dataset %s metadata is missing shard_count", rel.UID)
		}
		im.byUID[rel.UID] = rel
		im.baseOrder[rel.UID] = base
		im.shardCount[rel.UID] = count
		base += count
	}
	return im, nil
}

// ImportShard imports exactly one packed DATA shard into its logical slot.
func ImportShard(ctx context.Context, pool *pgxpool.Pool, arcsetID int64,
	datasetUID string, datasetSeq int) (int, error) {
	im, err := NewImporter(ctx, pool, arcsetID)
	if err != nil {
		return 0, err
	}
	return im.ImportShard(ctx, datasetUID, datasetSeq)
}

// ImportDataset imports every packed DATA shard of one registered dataset.
// It opens the dataset SQLite once, so callers importing many shards should
// prefer it over repeated ImportShard calls.
func (im *Importer) ImportDataset(ctx context.Context, datasetUID string) (int, error) {
	if datasetUID == "" {
		return 0, fmt.Errorf("dataset uid is required")
	}
	rel, ok := im.byUID[datasetUID]
	if !ok {
		return 0, fmt.Errorf("dataset %s is not registered in arcset %d", datasetUID, im.a.ID)
	}
	return im.importDataset(ctx, rel, nil, true)
}

// ImportShard imports one shard using the cached arcset metadata and dataset
// relations.
func (im *Importer) ImportShard(ctx context.Context, datasetUID string, datasetSeq int) (int, error) {
	if datasetUID == "" {
		return 0, fmt.Errorf("dataset uid is required")
	}
	if datasetSeq < 0 {
		return 0, fmt.Errorf("dataset seq must be non-negative")
	}
	rel, ok := im.byUID[datasetUID]
	if !ok {
		return 0, fmt.Errorf("dataset %s is not registered in arcset %d", datasetUID, im.a.ID)
	}
	if int64(datasetSeq) >= im.shardCount[datasetUID] {
		return 0, fmt.Errorf("dataset %s has no shard seq %d", datasetUID, datasetSeq)
	}

	dsDB, ds, err := openDataset(ctx, rel)
	if err != nil {
		return 0, err
	}
	defer dsDB.Close()

	sh, err := shard.NewDatasetStore(dsDB).FindBySeq(ctx, ds.ID, datasetSeq)
	if err != nil {
		return 0, err
	}
	if sh.State != "packed" {
		return 0, fmt.Errorf("dataset %s seq %d is %s, want packed",
			rel.UID, sh.Seq, sh.State)
	}
	return im.importShard(ctx, rel, ds, sh)
}

func (im *Importer) importDataset(ctx context.Context, rel arcset.RelationDatasetRow,
	onlySeq *int, requireAll bool) (int, error) {
	dsDB, ds, err := openDataset(ctx, rel)
	if err != nil {
		return 0, err
	}
	defer dsDB.Close()

	shards, err := shard.NewDatasetStore(dsDB).FindByDataset(ctx, ds.ID)
	if err != nil {
		return 0, fmt.Errorf("list dataset shards: %w", err)
	}
	if requireAll && int64(len(shards)) != im.shardCount[rel.UID] {
		return 0, fmt.Errorf("dataset %s has %d shards, want %d",
			rel.UID, len(shards), im.shardCount[rel.UID])
	}
	placed := 0
	found := false
	for _, sh := range shards {
		if onlySeq != nil && sh.Seq != *onlySeq {
			continue
		}
		found = true
		if sh.State != "packed" {
			if requireAll || onlySeq != nil {
				return placed, fmt.Errorf("dataset %s seq %d is %s, want packed",
					rel.UID, sh.Seq, sh.State)
			}
			continue
		}
		n, err := im.importShard(ctx, rel, ds, sh)
		if err != nil {
			return placed, err
		}
		placed += n
	}
	if onlySeq != nil && !found {
		return placed, fmt.Errorf("dataset %s has no shard seq %d", rel.UID, *onlySeq)
	}
	return placed, nil
}

func (im *Importer) importShard(ctx context.Context, rel arcset.RelationDatasetRow,
	ds *dataset.Dataset, sh *shard.Shard) (int, error) {

	if int64(sh.Seq) >= im.shardCount[rel.UID] {
		return 0, fmt.Errorf("dataset %s seq %d exceeds shard_count %d",
			rel.UID, sh.Seq, im.shardCount[rel.UID])
	}

	shardRoot, _ := ds.Metadata["shard_root"].(string)
	if shardRoot == "" {
		shardRoot = ds.CurrentPath
	}
	existing, err := im.store.FindDataShard(ctx, int64(im.a.ID), rel.DatasetRef, sh.Seq)
	if err != nil {
		return 0, err
	}
	if existing != nil {
		return 0, im.ensureReplica(ctx, existing.ID, shardRoot, sh.FilePath)
	}

	group, stripe, pos, partition, err := im.position(rel, sh.Seq)
	if err != nil {
		return 0, err
	}

	size := sh.FileSize
	if size == 0 {
		info, err := os.Stat(filepath.Join(shardRoot, sh.FilePath))
		if err != nil {
			return 0, fmt.Errorf("stat shard %s: %w", sh.FilePath, err)
		}
		size = info.Size()
	}
	if size > im.shardMaxBytes {
		return 0, fmt.Errorf("shard %s size %d exceeds shard_max_bytes %d",
			sh.FilePath, size, im.shardMaxBytes)
	}

	st, err := im.store.FindStripe(ctx, int64(im.a.ID), group, stripe)
	if err != nil {
		return 0, err
	}
	var stripeRows []*arcset.ShardRow
	if st != nil {
		stripeRows, err = im.store.ListStripeShards(ctx, st.ID)
		if err != nil {
			return 0, err
		}
	}
	var target *arcset.ShardRow
	for _, row := range stripeRows {
		if row.Pos != nil && *row.Pos == pos {
			target = row
			break
		}
	}
	switch {
	case target == nil:
	case target.Type == "PAD":
	case target.Type == "DATA":
		return 0, fmt.Errorf("logical slot group=%d stripe=%d pos=%d is occupied by dataset_ref=%d seq=%d",
			group, stripe, pos, derefInt64(target.DatasetRef), derefInt(target.Seq))
	default:
		return 0, fmt.Errorf("logical slot group=%d stripe=%d pos=%d is occupied by %s",
			group, stripe, pos, target.Type)
	}

	// Capacity is guaranteed by logical slots: each partition holds at most
	// stripes_per_group shards of one stripe position, and every shard is
	// bounded by shard_max_bytes. No per-import SUM scan is needed.
	invalidEC := st != nil && (st.ECCount > 0 || st.ECState == "ready" || st.ECState == "stale")
	if invalidEC {
		if err := im.store.DeleteECShards(ctx, int64(im.a.ID), group, stripe); err != nil {
			return 0, err
		}
	}

	row := target
	if row == nil {
		row = &arcset.ShardRow{ArcsetID: int64(im.a.ID)}
	}
	origName := filepath.Base(sh.FilePath)
	fileName := fmt.Sprintf("%0*dD-%s-%s", im.seqWidth, stripe, rel.DatasetKey, origName)
	partitionDir := fmt.Sprintf("%0*d", im.partitionWidth, partition)
	row.DatasetRef = int64Ptr(rel.DatasetRef)
	row.DatasetKey = stringPtr(rel.DatasetKey)
	row.Seq = intPtr(sh.Seq)
	row.StripeSeq = intPtr(stripe)
	row.GroupNo = intPtr(group)
	row.Pos = intPtr(pos)
	row.Partition = intPtr(partition)
	row.FilePath = filepath.Join(partitionDir, fileName)
	row.FileSize = size
	row.Type = "DATA"
	row.Checksum = stringPtr(sh.Checksum)
	row.Metadata = map[string]any{"data_bytes": size}
	if err := persistPlacedShard(ctx, im.store, row, shardRoot, sh.FilePath); err != nil {
		if isUniqueViolation(err) {
			existing, findErr := im.store.FindDataShard(ctx, int64(im.a.ID), rel.DatasetRef, sh.Seq)
			if findErr == nil && existing != nil {
				return 0, im.ensureReplica(ctx, existing.ID, shardRoot, sh.FilePath)
			}
		}
		return 0, err
	}
	return 1, nil
}

func (im *Importer) ensureReplica(ctx context.Context, shardID int64, root, relPath string) error {
	replicas, err := im.store.ListShardReplicas(ctx, shardID)
	if err != nil {
		return err
	}
	if len(replicas) > 0 {
		return nil
	}
	return im.store.UpsertShardReplica(ctx, &arcset.ReplicaRow{
		ShardID: shardID, Kind: "global", Root: root,
		RelPath: relPath, State: "online", Priority: 0,
	})
}

// position maps dataset_seq to the fixed logical slot derived from the sum of
// preceding dataset shard counts. Import order does not affect it.
func (im *Importer) position(rel arcset.RelationDatasetRow, seq int) (group, stripe, pos, partition int, err error) {
	globalOrder := im.baseOrder[rel.UID] + int64(seq)
	totalSlots := int64(im.groupCount) * int64(im.k) * im.stripesPerGroup
	if globalOrder >= totalSlots {
		return 0, 0, 0, 0, fmt.Errorf(
			"arcset capacity exceeded: global order %d >= %d DATA slots; run arcset expand",
			globalOrder, totalSlots)
	}
	stripeGlobal := globalOrder / int64(im.k)
	group = int(stripeGlobal / im.stripesPerGroup)
	stripe = int(stripeGlobal % im.stripesPerGroup)
	pos = int(globalOrder % int64(im.k))
	partition = arcset.PartitionFor(im.layout, group, pos, stripe, im.k, im.m)
	return group, stripe, pos, partition, nil
}

func openDataset(ctx context.Context, rel arcset.RelationDatasetRow) (*sql.DB, *dataset.Dataset, error) {
	dsDB, err := db.OpenDatasetSQLite(rel.SQLitePath, true)
	if err != nil {
		return nil, nil, fmt.Errorf("open dataset %s: %w", rel.UID, err)
	}
	dsStore := dataset.NewDatasetStore(dsDB)
	ds, err := dsStore.FindByID(ctx, 1)
	if err != nil {
		// Dataset SQLite normally has id=1; fall back to the only row.
		limit := 1
		all, findErr := dsStore.Find(ctx, dataset.Filter{Limit: &limit})
		if findErr != nil || len(all) == 0 {
			dsDB.Close()
			return nil, nil, fmt.Errorf("find dataset in %s: %w", rel.SQLitePath, err)
		}
		ds = all[0]
	}
	return dsDB, ds, nil
}

func persistPlacedShard(ctx context.Context, store *arcset.PGStore,
	row *arcset.ShardRow, shardRoot, shardFile string) error {
	if row.ID == 0 {
		if err := store.InsertShard(ctx, row); err != nil {
			return err
		}
	} else {
		if err := store.UpdateShardData(ctx, row); err != nil {
			return err
		}
		if err := store.DeleteShardReplicas(ctx, row.ID); err != nil {
			return err
		}
	}
	return store.UpsertShardReplica(ctx, &arcset.ReplicaRow{
		ShardID: row.ID, Kind: "global", Root: shardRoot,
		RelPath: shardFile, State: "online", Priority: 0,
	})
}

func parseEC(metadata map[string]any) (int, int, error) {
	ecStr := metaString(metadata, "ec")
	parts := strings.SplitN(ecStr, "+", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid arcset ec metadata %q", ecStr)
	}
	k, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid arcset ec metadata %q", ecStr)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid arcset ec metadata %q", ecStr)
	}
	if k <= 0 {
		return 0, 0, fmt.Errorf("invalid arcset ec k=%d", k)
	}
	return k, m, nil
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt(m map[string]any, key string) int {
	return int(metaInt64(m, key))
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

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }
func stringPtr(v string) *string {
	return &v
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
