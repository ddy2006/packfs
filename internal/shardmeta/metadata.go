// Package shardmeta reads and writes the TSV metadata exchanged between
// data-plane commands and metadata-plane commands.
package shardmeta

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

const (
	ShardsFile   = "shards.tsv"
	ReplicasFile = "replicas.tsv"
)

// SegmentRecord is one segment placement inside a packed shard.
type SegmentRecord struct {
	FileID     int   `json:"file_id"`
	Offset     int64 `json:"offset"`
	Size       int64 `json:"size"`
	Csize      int64 `json:"csize"`
	FileOffset int64 `json:"file_offset"`
	FileSize   int64 `json:"file_size"`
}

// ShardRecord is one shard row emitted by a data-plane command.
type ShardRecord struct {
	DatasetUID   string
	DatasetKey   string
	DatasetSeq   int
	ArcsetID     int64
	GroupNo      int
	StripeSeq    int
	Partition    int
	Pos          int
	Type         string
	LogicalPath  string
	FileSize     int64
	Checksum     string
	PaddedSize   int64
	OriginalSize int64
	Segments     []SegmentRecord
}

// ReplicaRecord is one physical replica emitted by a data-plane command.
type ReplicaRecord struct {
	DatasetUID string
	DatasetSeq int
	ArcsetID   int64
	Partition  int
	StripeSeq  int
	Pos        int
	Kind       string
	NodeIP     string
	Root       string
	RelPath    string
	State      string
	Priority   int
}

// WriteDataset writes shards.tsv and replicas.tsv for a dataset shard.
func WriteDataset(dir string, shard ShardRecord, replicas []ReplicaRecord) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create metadata dir: %w", err)
	}
	if err := writeRows(filepath.Join(dir, ShardsFile), [][]string{
		{
			shard.DatasetUID, shard.DatasetKey, strconv.Itoa(shard.DatasetSeq),
			shard.Type, shard.LogicalPath, strconv.FormatInt(shard.FileSize, 10),
			shard.Checksum, encodeSegments(shard.Segments),
		},
	}); err != nil {
		return err
	}
	rows := make([][]string, 0, len(replicas))
	for _, r := range replicas {
		rows = append(rows, []string{
			r.DatasetUID, strconv.Itoa(r.DatasetSeq), r.Kind, r.NodeIP,
			r.Root, r.RelPath, r.State, strconv.Itoa(r.Priority),
		})
	}
	return writeRows(filepath.Join(dir, ReplicasFile), rows)
}

// WriteDatasetReplicas writes only replicas.tsv for dataset scope.
func WriteDatasetReplicas(dir string, replicas []ReplicaRecord) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create metadata dir: %w", err)
	}
	rows := make([][]string, 0, len(replicas))
	for _, r := range replicas {
		rows = append(rows, []string{
			r.DatasetUID, strconv.Itoa(r.DatasetSeq), r.Kind, r.NodeIP,
			r.Root, r.RelPath, r.State, strconv.Itoa(r.Priority),
		})
	}
	return writeRows(filepath.Join(dir, ReplicasFile), rows)
}

// WriteArcsetReplicas writes only replicas.tsv for arcset scope.
func WriteArcsetReplicas(dir string, replicas []ReplicaRecord) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create metadata dir: %w", err)
	}
	rows := make([][]string, 0, len(replicas))
	for _, r := range replicas {
		rows = append(rows, []string{
			strconv.FormatInt(r.ArcsetID, 10), strconv.Itoa(r.Partition),
			strconv.Itoa(r.StripeSeq), strconv.Itoa(r.Pos), r.Kind, r.NodeIP,
			r.Root, r.RelPath, r.State, strconv.Itoa(r.Priority),
		})
	}
	return writeRows(filepath.Join(dir, ReplicasFile), rows)
}

// ReadDatasetReplicas reads only replicas.tsv for dataset scope.
func ReadDatasetReplicas(dir string) ([]ReplicaRecord, error) {
	_, replicas, err := readDatasetReplicas(dir)
	if err != nil {
		return nil, err
	}
	return replicas, nil
}

// ReadArcsetReplicas reads only replicas.tsv for arcset scope.
func ReadArcsetReplicas(dir string) ([]ReplicaRecord, error) {
	_, replicas, err := readArcsetReplicas(dir)
	if err != nil {
		return nil, err
	}
	return replicas, nil
}

// ReadDataset reads shards.tsv and replicas.tsv for dataset metadata.
func ReadDataset(dir string) ([]ShardRecord, []ReplicaRecord, error) {
	shardRows, err := readRows(filepath.Join(dir, ShardsFile))
	if err != nil {
		return nil, nil, err
	}
	var shards []ShardRecord
	for _, row := range shardRows {
		if len(row) < 8 {
			return nil, nil, fmt.Errorf("invalid %s row: got %d columns", ShardsFile, len(row))
		}
		seq, err := strconv.Atoi(row[2])
		if err != nil {
			return nil, nil, fmt.Errorf("invalid dataset_seq %q: %w", row[2], err)
		}
		size, err := strconv.ParseInt(row[5], 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid file_size %q: %w", row[5], err)
		}
		segs, err := decodeSegments(row[7])
		if err != nil {
			return nil, nil, err
		}
		shards = append(shards, ShardRecord{
			DatasetUID: row[0], DatasetKey: row[1], DatasetSeq: seq, Type: row[3],
			LogicalPath: row[4], FileSize: size, Checksum: row[6], Segments: segs,
		})
	}

	_, replicas, err := readDatasetReplicas(dir)
	if err != nil {
		return nil, nil, err
	}
	return shards, replicas, nil
}

func readDatasetReplicas(dir string) ([]ShardRecord, []ReplicaRecord, error) {
	rows, err := readRows(filepath.Join(dir, ReplicasFile))
	if err != nil {
		return nil, nil, err
	}
	var replicas []ReplicaRecord
	for _, row := range rows {
		if len(row) < 8 {
			return nil, nil, fmt.Errorf("invalid %s row: got %d columns", ReplicasFile, len(row))
		}
		seq, err := strconv.Atoi(row[1])
		if err != nil {
			return nil, nil, fmt.Errorf("invalid dataset_seq %q: %w", row[1], err)
		}
		priority, _ := strconv.Atoi(row[7])
		replicas = append(replicas, ReplicaRecord{
			DatasetUID: row[0], DatasetSeq: seq, Kind: row[2], NodeIP: row[3],
			Root: row[4], RelPath: row[5], State: row[6], Priority: priority,
		})
	}
	return nil, replicas, nil
}

// WriteArcset writes shards.tsv and replicas.tsv for EC/PAD shards.
func WriteArcset(dir string, shards []ShardRecord, replicas []ReplicaRecord) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create metadata dir: %w", err)
	}
	rows := make([][]string, 0, len(shards))
	for _, s := range shards {
		rows = append(rows, []string{
			strconv.FormatInt(s.ArcsetID, 10), strconv.Itoa(s.GroupNo),
			strconv.Itoa(s.StripeSeq), strconv.Itoa(s.Partition), strconv.Itoa(s.Pos),
			s.Type, s.LogicalPath, strconv.FormatInt(s.FileSize, 10), s.Checksum,
			strconv.FormatInt(s.PaddedSize, 10), strconv.FormatInt(s.OriginalSize, 10),
		})
	}
	if err := writeRows(filepath.Join(dir, ShardsFile), rows); err != nil {
		return err
	}
	replicaRows := make([][]string, 0, len(replicas))
	for _, r := range replicas {
		replicaRows = append(replicaRows, []string{
			strconv.FormatInt(r.ArcsetID, 10), strconv.Itoa(r.Partition),
			strconv.Itoa(r.StripeSeq), strconv.Itoa(r.Pos), r.Kind, r.NodeIP,
			r.Root, r.RelPath, r.State, strconv.Itoa(r.Priority),
		})
	}
	return writeRows(filepath.Join(dir, ReplicasFile), replicaRows)
}

// WriteArcsetData writes recovered DATA metadata for arcset import-recovered.
func WriteArcsetData(dir string, shard ShardRecord, replicas []ReplicaRecord) error {
	return WriteArcsetDataShards(dir, []ShardRecord{shard}, replicas)
}

// WriteArcsetDataShards writes multiple recovered DATA rows for one import.
func WriteArcsetDataShards(dir string, shards []ShardRecord, replicas []ReplicaRecord) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create metadata dir: %w", err)
	}
	rows := make([][]string, 0, len(shards))
	for _, shard := range shards {
		rows = append(rows, []string{
			shard.DatasetUID, shard.DatasetKey, strconv.Itoa(shard.DatasetSeq),
			strconv.Itoa(shard.GroupNo), strconv.Itoa(shard.StripeSeq),
			strconv.Itoa(shard.Partition), strconv.Itoa(shard.Pos), shard.Type,
			shard.LogicalPath, strconv.FormatInt(shard.FileSize, 10), shard.Checksum,
			strconv.FormatInt(shard.PaddedSize, 10), strconv.FormatInt(shard.OriginalSize, 10),
		})
	}
	if err := writeRows(filepath.Join(dir, ShardsFile), rows); err != nil {
		return err
	}
	return WriteArcsetReplicas(dir, replicas)
}

// ReadArcsetData reads recovered DATA metadata written by stripe recover.
func ReadArcsetData(dir string) ([]ShardRecord, []ReplicaRecord, error) {
	rows, err := readRows(filepath.Join(dir, ShardsFile))
	if err != nil {
		return nil, nil, err
	}
	var shards []ShardRecord
	for _, row := range rows {
		if len(row) < 13 {
			return nil, nil, fmt.Errorf("invalid recovered DATA row: got %d columns", len(row))
		}
		s := ShardRecord{
			DatasetUID: row[0], DatasetKey: row[1], Type: row[7], LogicalPath: row[8], Checksum: row[10],
		}
		s.DatasetSeq, _ = strconv.Atoi(row[2])
		s.GroupNo, _ = strconv.Atoi(row[3])
		s.StripeSeq, _ = strconv.Atoi(row[4])
		s.Partition, _ = strconv.Atoi(row[5])
		s.Pos, _ = strconv.Atoi(row[6])
		s.FileSize, _ = strconv.ParseInt(row[9], 10, 64)
		s.PaddedSize, _ = strconv.ParseInt(row[11], 10, 64)
		s.OriginalSize, _ = strconv.ParseInt(row[12], 10, 64)
		shards = append(shards, s)
	}
	_, replicas, err := readArcsetReplicas(dir)
	if err != nil {
		return nil, nil, err
	}
	return shards, replicas, nil
}

// ReadArcset reads shards.tsv and replicas.tsv for EC/PAD metadata.
func ReadArcset(dir string) ([]ShardRecord, []ReplicaRecord, error) {
	shardRows, err := readRows(filepath.Join(dir, ShardsFile))
	if err != nil {
		return nil, nil, err
	}
	var shards []ShardRecord
	for _, row := range shardRows {
		if len(row) < 11 {
			return nil, nil, fmt.Errorf("invalid %s row: got %d columns", ShardsFile, len(row))
		}
		s := ShardRecord{Type: row[5], LogicalPath: row[6], Checksum: row[8]}
		s.ArcsetID, _ = strconv.ParseInt(row[0], 10, 64)
		s.GroupNo, _ = strconv.Atoi(row[1])
		s.StripeSeq, _ = strconv.Atoi(row[2])
		s.Partition, _ = strconv.Atoi(row[3])
		s.Pos, _ = strconv.Atoi(row[4])
		s.FileSize, _ = strconv.ParseInt(row[7], 10, 64)
		s.PaddedSize, _ = strconv.ParseInt(row[9], 10, 64)
		s.OriginalSize, _ = strconv.ParseInt(row[10], 10, 64)
		shards = append(shards, s)
	}

	_, replicas, err := readArcsetReplicas(dir)
	if err != nil {
		return nil, nil, err
	}
	return shards, replicas, nil
}

func readArcsetReplicas(dir string) ([]ShardRecord, []ReplicaRecord, error) {
	rows, err := readRows(filepath.Join(dir, ReplicasFile))
	if err != nil {
		return nil, nil, err
	}
	var replicas []ReplicaRecord
	for _, row := range rows {
		if len(row) < 10 {
			return nil, nil, fmt.Errorf("invalid %s row: got %d columns", ReplicasFile, len(row))
		}
		r := ReplicaRecord{Kind: row[4], NodeIP: row[5], Root: row[6],
			RelPath: row[7], State: row[8]}
		r.ArcsetID, _ = strconv.ParseInt(row[0], 10, 64)
		r.Partition, _ = strconv.Atoi(row[1])
		r.StripeSeq, _ = strconv.Atoi(row[2])
		r.Pos, _ = strconv.Atoi(row[3])
		r.Priority, _ = strconv.Atoi(row[9])
		replicas = append(replicas, r)
	}
	return nil, replicas, nil
}

func writeRows(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	w.Comma = '\t'
	for _, row := range rows {
		if err := w.Write(row); err != nil {
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

func readRows(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.Comma = '\t'
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return rows, nil
}

func encodeSegments(segs []SegmentRecord) string {
	if len(segs) == 0 {
		return "[]"
	}
	raw, _ := json.Marshal(segs)
	return string(raw)
}

func decodeSegments(raw string) ([]SegmentRecord, error) {
	if raw == "" || raw == "[]" {
		return nil, nil
	}
	var segs []SegmentRecord
	if err := json.Unmarshal([]byte(raw), &segs); err != nil {
		return nil, fmt.Errorf("decode segments: %w", err)
	}
	return segs, nil
}
