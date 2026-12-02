package shard

import (
	"database/sql"
	"time"
)

// Shard represents a row in the t_shard table.
type Shard struct {
	ID  int
	Seq int
	// FilePath is the canonical logical path (t_shard.logical_path).
	FilePath string
	// State is the dataset-side build state: planned/packing/packed/failed.
	State     string
	FileSize  int64
	Type      string
	Checksum  string
	Metadata  map[string]any
	LastCheck time.Time
	Arcset    sql.NullInt64
	Dataset   sql.NullInt64
}

// Replica represents one physical copy of a shard (t_shard_replica).
type Replica struct {
	ID        int
	ShardID   int
	Kind      string // global / node / object / offline
	NodeIP    string // node only
	Root      string
	RelPath   string // empty means logical_path
	State     string // online / offline / staging
	Priority  int    // lower first
	Metadata  map[string]any
	LastCheck time.Time
}

// SegmentDef describes one segment to pack. Path is relative to SourceRoot
// unless absolute; Offset/Size select a byte range of the source file.
type SegmentDef struct {
	Path     string
	Offset   int64
	Size     int64
	FileID   int
	FileSize int64
}

// UnpackInfo is a segment position + original file path, used for unpacking.
type UnpackInfo struct {
	FilePath   string
	Offset     int64
	Size       int64
	Csize      int64
	FileOffset int64
	FileSize   int64
}

// Segment represents a row in the t_segment table.
type Segment struct {
	ID         int
	Offset     int64
	Size       int64
	Csize      int64
	Shard      int
	File       int
	FileOffset int64
	FileSize   int64
}
