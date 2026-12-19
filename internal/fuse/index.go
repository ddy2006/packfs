// Package fuse provides a read-only FUSE filesystem for packfs datasets.
// It builds an in-memory index from the SQLite database mapping file paths
// to their physical byte ranges in shard files, then exposes them via FUSE.
package fuse

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kaichao/gopkg/errors"
)

// SegmentLoc describes where a file segment lives on disk.
type SegmentLoc struct {
	DatasetUID string // owning dataset (used for access accounting)
	ShardPath  string // absolute path to the shard file
	Offset     int64  // byte offset within the shard file
	Size       int64  // uncompressed data size
	Csize      int64  // compressed data size (0 = not segment-compressed)
	FileOffset int64  // byte offset within the original file
	FileSize   int64  // total original file size
}

// Index maps virtual file paths to their physical segment locations.
// file_path (as stored in t_file, relative) → ordered list of SegmentLoc.
type Index struct {
	Files    map[string][]SegmentLoc
	Format   string // bin / tar
	Compress string // "", "segment:zstd", "segment:xz", "zstd", "xz"

	// OnAccess is invoked asynchronously (at most once per dataset per minute)
	// when file data is actually read through the mount.
	OnAccess   func(datasetUID string)
	accessMu   sync.Mutex
	lastAccess map[string]time.Time
}

const accessTouchInterval = time.Minute

func (idx *Index) touchAccess(datasetUID string) {
	if idx == nil || idx.OnAccess == nil || datasetUID == "" {
		return
	}
	idx.accessMu.Lock()
	if idx.lastAccess == nil {
		idx.lastAccess = make(map[string]time.Time)
	}
	now := time.Now()
	if last, ok := idx.lastAccess[datasetUID]; ok && now.Sub(last) < accessTouchInterval {
		idx.accessMu.Unlock()
		return
	}
	idx.lastAccess[datasetUID] = now
	idx.accessMu.Unlock()
	go idx.OnAccess(datasetUID)
}

// MountOptions selects the dataset index to build.
type MountOptions struct {
	DatasetID   int
	DatasetUID  string
	DatasetRoot string
	ShardPaths  map[string]string // logical shard path -> resolved physical path
	Format      string
	Compress    string
}

// BuildIndex queries the database and builds an in-memory index for all files
// belonging to the given dataset. DatasetRoot is where shard files live.
func BuildIndex(ctx context.Context, db *sql.DB, opts MountOptions) (*Index, error) {
	if opts.Format == "" {
		opts.Format = "bin"
	}
	if err := ValidateFormatForMount(opts.Format); err != nil {
		return nil, err
	}
	if err := ValidateCompress(opts.Compress); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(opts.DatasetRoot) {
		return nil, fmt.Errorf("dataset shard root must be absolute: %q", opts.DatasetRoot)
	}

	query := `
		SELECT f.file_path, f.file_size,
		       COALESCE(s.logical_path, '') AS shard_rel,
		       COALESCE(seg.offset, 0), COALESCE(seg.size, 0), COALESCE(seg.csize, 0),
		       COALESCE(seg.file_offset, 0)
		FROM t_file f
		JOIN t_segment seg ON seg.file = f.id
		JOIN t_shard s ON s.id = seg.shard
		WHERE f.dataset = ?
		ORDER BY f.file_path, COALESCE(seg.file_offset, 0), seg.id`

	rows, err := db.QueryContext(ctx, query, opts.DatasetID)
	if err != nil {
		return nil, errors.WrapE(err, "query file segments", "dataset_id", opts.DatasetID)
	}
	defer rows.Close()

	idx := &Index{
		Files:    make(map[string][]SegmentLoc),
		Format:   opts.Format,
		Compress: opts.Compress,
	}

	for rows.Next() {
		var fp string
		var fileSize int64
		var shardRel string
		var offset, size, csize, fileOffset int64
		if err := rows.Scan(&fp, &fileSize, &shardRel, &offset, &size, &csize, &fileOffset); err != nil {
			return nil, errors.WrapE(err, "scan segment row")
		}
		if err := ValidateVirtualPath(fp); err != nil {
			return nil, err
		}
		if shardRel == "" {
			return nil, fmt.Errorf("file %s has empty shard path", fp)
		}

		shardAbs := filepath.Join(opts.DatasetRoot, shardRel)
		if resolved := opts.ShardPaths[shardRel]; resolved != "" {
			shardAbs = resolved
		}
		idx.Files[fp] = append(idx.Files[fp], SegmentLoc{
			DatasetUID: opts.DatasetUID,
			ShardPath:  shardAbs,
			Offset:     offset,
			Size:       size,
			Csize:      csize,
			FileOffset: fileOffset,
			FileSize:   fileSize,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, errors.WrapE(err, "iterate segment rows")
	}

	return idx, nil
}

// DirTree builds a virtual directory tree from the file paths in the index.
// Returns a tree of path nodes where leaves hold segment locations.
func (idx *Index) DirTree() *DirNode {
	root := &DirNode{
		Name:     "/",
		Children: make(map[string]*DirNode),
	}

	for fp, segs := range idx.Files {
		parts := splitPath(fp)
		cur := root
		for i, part := range parts {
			if i == len(parts)-1 {
				// leaf: file node
				cur.Children[part] = &DirNode{
					Name:     part,
					Segments: segs,
				}
			} else {
				// intermediate directory
				if cur.Children[part] == nil {
					cur.Children[part] = &DirNode{
						Name:     part,
						Children: make(map[string]*DirNode),
					}
				}
				cur = cur.Children[part]
			}
		}
	}

	return root
}

// DirNode is a node in the virtual directory tree.
type DirNode struct {
	Name     string
	Children map[string]*DirNode // nil for files
	Segments []SegmentLoc        // nil for directories
}

// IsDir returns true if this node is a directory.
func (n *DirNode) IsDir() bool { return n.Segments == nil }

// FileSize returns the total uncompressed file size by summing all segment sizes.
func (n *DirNode) FileSize() int64 {
	var total int64
	for _, s := range n.Segments {
		total += s.Size
	}
	return total
}

// ValidateFormatForMount rejects formats that cannot be read through FUSE.
func ValidateFormatForMount(format string) error {
	switch format {
	case "bin", "tar":
		return nil
	case "iso":
		return fmt.Errorf("ISO shard does not support FUSE random reads; use dataset unpack")
	default:
		return fmt.Errorf("unsupported shard format for FUSE: %q", format)
	}
}

// ValidateCompress rejects compression modes that are not implemented.
func ValidateCompress(compress string) error {
	switch compress {
	case "", "zstd", "xz", "segment:zstd", "segment:xz":
		return nil
	default:
		return fmt.Errorf("unsupported compress mode for FUSE: %q", compress)
	}
}

// ValidateVirtualPath rejects paths that could escape the mount root.
func ValidateVirtualPath(p string) error {
	if p == "" || filepath.IsAbs(p) {
		return fmt.Errorf("invalid virtual path %q", p)
	}
	clean := filepath.Clean(p)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe virtual path %q", p)
	}
	return nil
}

func splitPath(p string) []string {
	p = filepath.Clean(p)
	// Split into components, handling leading/trailing slashes
	var parts []string
	for _, part := range strings.Split(p, string(filepath.Separator)) {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	return parts
}
