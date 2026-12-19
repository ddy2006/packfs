// Package fsck provides read-only integrity checks for dataset and arcset
// filesystems. It never changes database state.
package fsck

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options controls fsck checks.
type Options struct {
	Checksum     bool
	EC           bool
	DatasetDBDir string // optional override for arcset relation SQLite paths
}

// Issue is one failed check.
type Issue struct {
	Kind   string `json:"kind"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

// Report is the result of a read-only check.
type Report struct {
	Target string  `json:"target"`
	Shards int     `json:"shards"`
	Files  int     `json:"files"`
	Issues []Issue `json:"issues"`
	OK     bool    `json:"ok"`
}

func (r *Report) add(kind, path, detail string) {
	r.Issues = append(r.Issues, Issue{Kind: kind, Path: path, Detail: detail})
}

func (r *Report) finish() *Report {
	if r.Issues == nil {
		r.Issues = []Issue{}
	}
	r.OK = len(r.Issues) == 0
	return r
}

// CheckDataset checks one dataset SQLite and the DATA shards under shard_root.
func CheckDataset(ctx context.Context, sqlitePath string, opts Options) (*Report, error) {
	dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
	if err != nil {
		return nil, fmt.Errorf("open dataset sqlite: %w", err)
	}
	defer dsDB.Close()

	store := dataset.NewDatasetStore(dsDB)
	limit := 1
	all, err := store.Find(ctx, dataset.Filter{Limit: &limit})
	if err != nil {
		return nil, fmt.Errorf("list dataset: %w", err)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("dataset sqlite contains no dataset")
	}
	ds := all[0]
	report := &Report{Target: "dataset:" + ds.UID}
	if ds.Status != "built" {
		report.add("dataset_status", ds.UID, "status="+ds.Status)
	}

	shardRoot, _ := ds.Metadata["shard_root"].(string)
	if shardRoot == "" {
		shardRoot = filepath.Join(filepath.Dir(sqlitePath), "shard")
	}
	if !filepath.IsAbs(shardRoot) {
		report.add("shard_root", shardRoot, "shard root is not absolute")
	}
	format, _ := ds.Metadata["format"].(string)
	if format == "" {
		format = "bin"
	}
	compress, _ := ds.Metadata["compress"].(string)
	shardCompress := compress == "zstd" || compress == "xz"

	shardStore := shard.NewDatasetStore(dsDB)
	shards, err := shardStore.FindByDataset(ctx, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("list dataset shards: %w", err)
	}
	report.Shards = len(shards)

	resolved, err := location.ResolveDataset(ctx, sqlitePath, location.Filter{}, nil)
	if err != nil {
		return nil, fmt.Errorf("resolve dataset shards: %w", err)
	}
	if location.AnyUnavailable(resolved) {
		pool, _ := db.OpenPostgres(ctx)
		if pool != nil {
			defer pool.Close()
			resolved, err = location.ResolveDataset(ctx, sqlitePath, location.Filter{}, pool)
			if err != nil {
				return nil, fmt.Errorf("resolve dataset shards with PG fallback: %w", err)
			}
		}
	}
	shardPaths := make(map[string]string, len(resolved))
	for _, sp := range resolved {
		for _, r := range sp.Replicas {
			if r.Available {
				shardPaths[sp.LogicalPath] = r.Path
				break
			}
		}
	}

	files, err := store.ListFiles(ctx, ds.ID)
	if err != nil {
		return nil, fmt.Errorf("list dataset files: %w", err)
	}
	report.Files = len(files)
	fileSizes := make(map[string]int64, len(files))
	for _, f := range files {
		fileSizes[f.FilePath] = f.FileSize
	}

	fileSegments := map[string][]shard.UnpackInfo{}
	for _, sh := range shards {
		path := filepath.Join(shardRoot, sh.FilePath)
		if resolved := shardPaths[sh.FilePath]; resolved != "" {
			path = resolved
		}
		info, err := os.Stat(path)
		if err != nil {
			report.add("missing_shard", sh.FilePath, err.Error())
			continue
		}
		if sh.FileSize > 0 && info.Size() != sh.FileSize {
			report.add("shard_size", sh.FilePath,
				fmt.Sprintf("db=%d disk=%d", sh.FileSize, info.Size()))
		}
		if opts.Checksum && sh.Checksum != "" {
			sum, err := ec.ChecksumFile(path)
			if err != nil {
				report.add("shard_checksum", sh.FilePath, err.Error())
			} else if sum != sh.Checksum {
				report.add("shard_checksum", sh.FilePath, "checksum mismatch")
			}
		}

		infos, err := shardStore.ListUnpackInfo(ctx, sh.ID)
		if err != nil {
			report.add("segment_read", sh.FilePath, err.Error())
			continue
		}
		for _, seg := range infos {
			fileSegments[seg.FilePath] = append(fileSegments[seg.FilePath], seg)
			if seg.Offset < 0 || seg.Size < 0 || seg.Csize < 0 || seg.FileOffset < 0 {
				report.add("segment_range", seg.FilePath,
					fmt.Sprintf("offset=%d size=%d csize=%d file_offset=%d",
						seg.Offset, seg.Size, seg.Csize, seg.FileOffset))
				continue
			}
			if shardCompress {
				continue
			}
			size := seg.Size
			if seg.Csize > 0 {
				size = seg.Csize
			}
			if seg.Offset+size > info.Size() {
				report.add("segment_range", seg.FilePath,
					fmt.Sprintf("offset+size=%d exceeds shard size=%d", seg.Offset+size, info.Size()))
			}
		}
	}

	for fp, segs := range fileSegments {
		if len(segs) == 0 {
			continue
		}
		sort.SliceStable(segs, func(i, j int) bool {
			if segs[i].FileOffset != segs[j].FileOffset {
				return segs[i].FileOffset < segs[j].FileOffset
			}
			return segs[i].Offset < segs[j].Offset
		})
		var sum int64
		hasOffset := false
		for _, seg := range segs {
			sum += seg.Size
			if seg.FileOffset > 0 {
				hasOffset = true
			}
		}
		if expected, ok := fileSizes[fp]; ok && sum != expected {
			report.add("file_size", fp, fmt.Sprintf("segments=%d file=%d", sum, expected))
		}
		if hasOffset {
			var next int64
			for _, seg := range segs {
				if seg.FileOffset != next {
					report.add("file_offset", fp,
						fmt.Sprintf("expected=%d actual=%d", next, seg.FileOffset))
				}
				next = seg.FileOffset + seg.Size
			}
		}
	}
	for fp := range fileSizes {
		if len(fileSegments[fp]) == 0 {
			report.add("missing_segments", fp, "file has no segments")
		}
	}

	if format != "bin" && format != "tar" && format != "iso" {
		report.add("format", format, "unsupported format")
	}
	return report.finish(), nil
}

// CheckArcset checks PG placement and all shard files.
func CheckArcset(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, opts Options) (*Report, error) {
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	report := &Report{Target: fmt.Sprintf("arcset:%d", arcsetID)}
	if !filepath.IsAbs(a.CurrentPath) {
		report.add("current_path", a.CurrentPath, "arcset current_path is not absolute")
	}
	rows, err := store.ListShards(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list arcset shards: %w", err)
	}
	resolved, err := location.ResolveArcset(ctx, pool, arcsetID, location.Filter{})
	if err != nil {
		return nil, err
	}
	paths := map[string]location.ShardPath{}
	for _, sh := range resolved {
		if sh.Type == "DATA" {
			paths[fmt.Sprintf("d:%d/%d", sh.DatasetRef, sh.DatasetSeq)] = sh
		}
		paths[fsckPlacementKey(sh.GroupNo, sh.StripeSeq, sh.Pos)] = sh
	}
	report.Shards = len(rows)
	for _, row := range rows {
		path, reason := fsckPath(paths, row)
		if path == "" {
			report.add("missing_shard", row.FilePath, reason)
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			report.add("missing_shard", row.FilePath, err.Error())
			continue
		}
		if row.FileSize > 0 && info.Size() != row.FileSize {
			report.add("shard_size", row.FilePath,
				fmt.Sprintf("db=%d disk=%d", row.FileSize, info.Size()))
		}
		if opts.Checksum && row.Checksum != nil && *row.Checksum != "" {
			sum, err := ec.ChecksumFile(path)
			if err != nil {
				report.add("shard_checksum", row.FilePath, err.Error())
			} else if sum != *row.Checksum {
				report.add("shard_checksum", row.FilePath, "checksum mismatch")
			}
		}
	}

	relations, err := store.ListRelations(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("list relations: %w", err)
	}
	dataByRef := map[int64]map[int]bool{}
	for _, row := range rows {
		if row.Type != "DATA" || row.DatasetRef == nil || row.Seq == nil {
			continue
		}
		if dataByRef[*row.DatasetRef] == nil {
			dataByRef[*row.DatasetRef] = map[int]bool{}
		}
		dataByRef[*row.DatasetRef][*row.Seq] = true
	}
	for _, rel := range relations {
		sqlitePath := rel.SQLitePath
		if opts.DatasetDBDir != "" {
			sqlitePath = filepath.Join(opts.DatasetDBDir, rel.UID+".db")
		}
		dsDB, err := db.OpenDatasetSQLite(sqlitePath, true)
		if err != nil {
			report.add("dataset_sqlite", rel.UID, err.Error())
			continue
		}
		dsStore := dataset.NewDatasetStore(dsDB)
		ds, err := dsStore.FindByUID(ctx, rel.UID)
		if err != nil {
			report.add("dataset_sqlite", rel.UID, err.Error())
			dsDB.Close()
			continue
		}
		fileCount, err := dsStore.CountFiles(ctx, ds.ID)
		if err != nil {
			report.add("dataset_sqlite", rel.UID, err.Error())
			dsDB.Close()
			continue
		}
		report.Files += fileCount

		shards, err := shard.NewDatasetStore(dsDB).FindByDataset(ctx, ds.ID)
		if err != nil {
			report.add("dataset_sqlite", rel.UID, err.Error())
			dsDB.Close()
			continue
		}
		seqs := map[int]bool{}
		for _, sh := range shards {
			seqs[sh.Seq] = true
			if !dataByRef[rel.DatasetRef][sh.Seq] {
				report.add("dataset_mapping", rel.UID,
					fmt.Sprintf("dataset seq=%d missing in PG", sh.Seq))
			}
		}
		for seq := range dataByRef[rel.DatasetRef] {
			if !seqs[seq] {
				report.add("dataset_mapping", rel.UID,
					fmt.Sprintf("PG seq=%d missing in dataset", seq))
			}
		}
		dsDB.Close()
	}

	k, m, err := parseEC(a.Metadata)
	if err != nil {
		report.add("ec_metadata", a.Name, err.Error())
		return report.finish(), nil
	}
	if m > 0 {
		if err := checkStripes(rows, k, m, opts.EC, report, paths); err != nil {
			return nil, err
		}
	}
	return report.finish(), nil
}

func fsckPath(paths map[string]location.ShardPath, row *arcset.ShardRow) (string, string) {
	var key string
	if row.Type == "DATA" && row.DatasetRef != nil && row.Seq != nil {
		key = fmt.Sprintf("d:%d/%d", *row.DatasetRef, *row.Seq)
	} else if row.GroupNo != nil && row.StripeSeq != nil && row.Pos != nil {
		key = fsckPlacementKey(*row.GroupNo, *row.StripeSeq, *row.Pos)
	}
	sh, ok := paths[key]
	if !ok {
		return "", "no resolved replica"
	}
	for _, r := range sh.Replicas {
		if r.Available {
			return r.Path, ""
		}
	}
	if len(sh.Replicas) == 0 {
		return "", "no replicas"
	}
	return "", sh.Replicas[0].Reason
}

func fsckPlacementKey(group, stripe, pos int) string {
	return fmt.Sprintf("p:%d/%d/%d", group, stripe, pos)
}

func checkStripes(rows []*arcset.ShardRow, k, m int, verify bool,
	report *Report, paths map[string]location.ShardPath) error {
	type key struct{ group, stripe int }
	stripes := map[key]map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.GroupNo == nil || row.StripeSeq == nil || row.Pos == nil {
			continue
		}
		key := key{*row.GroupNo, *row.StripeSeq}
		if stripes[key] == nil {
			stripes[key] = map[int]*arcset.ShardRow{}
		}
		stripes[key][*row.Pos] = row
	}
	for key, positions := range stripes {
		for pos := 0; pos < k; pos++ {
			row := positions[pos]
			if row == nil {
				report.add("stripe", fmt.Sprintf("group=%d seq=%d", key.group, key.stripe),
					fmt.Sprintf("missing data pos=%d", pos))
			} else if row.Type != "DATA" && row.Type != "PAD" {
				report.add("stripe", row.FilePath, fmt.Sprintf("pos=%d type=%s", pos, row.Type))
			}
		}
		for pos := k; pos < k+m; pos++ {
			row := positions[pos]
			if row == nil {
				report.add("stripe", fmt.Sprintf("group=%d seq=%d", key.group, key.stripe),
					fmt.Sprintf("missing EC pos=%d", pos))
			} else if row.Type != "EC" {
				report.add("stripe", row.FilePath, fmt.Sprintf("pos=%d type=%s", pos, row.Type))
			}
		}
		if !verify {
			continue
		}
		for pos := 0; pos < k; pos++ {
			row := positions[pos]
			if row == nil || row.Type != "PAD" {
				continue
			}
			path, _ := fsckPath(paths, row)
			if path == "" {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				report.add("missing_shard", row.FilePath, err.Error())
				continue
			}
			if info.Size() != 0 {
				report.add("pad_size", row.FilePath,
					fmt.Sprintf("PAD size is %d, want 0", info.Size()))
			}
		}
		for pos := k; pos < k+m; pos++ {
			row := positions[pos]
			if row == nil || row.Type != "EC" {
				continue
			}
			path, _ := fsckPath(paths, row)
			if path == "" {
				continue
			}
			if row.Checksum == nil || *row.Checksum == "" {
				report.add("ec_checksum", row.FilePath, "metadata has no checksum")
				continue
			}
			sum, err := ec.ChecksumFile(path)
			if err != nil {
				report.add("ec_checksum", row.FilePath, err.Error())
			} else if sum != *row.Checksum {
				report.add("ec_checksum", row.FilePath, "checksum mismatch")
			}
		}
	}
	return nil
}

func parseEC(metadata map[string]any) (int, int, error) {
	raw, _ := metadata["ec"].(string)
	parts := strings.SplitN(raw, "+", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid ec metadata %q", raw)
	}
	k, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid ec k in %q", raw)
	}
	m, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid ec m in %q", raw)
	}
	return k, m, nil
}
