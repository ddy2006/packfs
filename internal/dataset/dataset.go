package dataset

// Dataset represents a row in the t_dataset table.
type Dataset struct {
	ID          int
	UID         string
	Name        string
	Label       string
	Status      string
	Metadata    map[string]any
	CurrentPath string
	Comment     string
}

// File represents a row in the t_file table.
type File struct {
	FilePath string         `json:"file_path"`
	FileSize int64          `json:"file_size"`
	Metadata map[string]any `json:"metadata,omitempty"`
	Checksum string         `json:"checksum"`
	Dataset  int            `json:"dataset"`
}

// SegmentDesc describes a file portion to be packed into a shard.
type SegmentDesc struct {
	FilePath    string
	FileSize    int64
	FileOffset  int64
	SegmentSize int64
	FileID      int
}

// ShardDef groups segments from a single dataset into one shard.
type ShardDef struct {
	Seq       int
	DatasetID int
	Segments  []SegmentDesc
}

// Filter for querying datasets.
type Filter struct {
	ID    *int
	Name  *string
	Limit *int
}
