package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
)

type datasetResponse struct {
	UID         string         `json:"uid"`
	Name        string         `json:"name"`
	Status      string         `json:"status"`
	CurrentPath string         `json:"current_path"`
	SQLitePath  string         `json:"sqlite_path"`
	Metadata    map[string]any `json:"metadata"`
	ShardCount  int            `json:"shard_count"`
	FileCount   int64          `json:"file_count"`
	TotalBytes  int64          `json:"total_bytes"`
}

func newDatasetResponse(info datasetops.Info) datasetResponse {
	ds := info.Dataset
	return datasetResponse{
		UID:         ds.UID,
		Name:        ds.Name,
		Status:      ds.Status,
		CurrentPath: ds.CurrentPath,
		SQLitePath:  info.SQLitePath,
		Metadata:    ds.Metadata,
		ShardCount:  info.ShardCount,
		FileCount:   metaInt64(ds.Metadata, "num_files"),
		TotalBytes:  metaInt64(ds.Metadata, "total_bytes"),
	}
}

type createDatasetRequest struct {
	RootDir         string `json:"root_dir"`
	Name            string `json:"name"`
	ShardRoot       string `json:"shard_root"`
	ShardObjectRoot string `json:"shard_object_root"`
	PlanFile        string `json:"plan_file"`
	Format          string `json:"format"`
	Compress        string `json:"compress"`
	ShardMaxBytes   int64  `json:"shard_max_bytes"`
}

func (s *Server) listDatasets(w http.ResponseWriter, r *http.Request) {
	infos, err := datasetops.Scan(r.Context(), s.DBDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeOK(w, []datasetResponse{})
			return
		}
		writeOpError(w, err)
		return
	}
	out := make([]datasetResponse, len(infos))
	for i, info := range infos {
		out[i] = newDatasetResponse(info)
	}
	writeOK(w, out)
}

func (s *Server) createDataset(w http.ResponseWriter, r *http.Request) {
	var req createDatasetRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.RootDir == "" {
		writeError(w, http.StatusBadRequest, "root_dir is required")
		return
	}
	if req.PlanFile != "" && !filepath.IsAbs(req.PlanFile) {
		writeError(w, http.StatusBadRequest, "plan_file must be an absolute path")
		return
	}
	if req.ShardMaxBytes <= 0 {
		writeError(w, http.StatusBadRequest, "shard_max_bytes must be positive")
		return
	}
	result, err := datasetops.Create(r.Context(), datasetops.CreateOptions{
		RootDir:       req.RootDir,
		Name:          req.Name,
		DBDir:         s.DBDir,
		TargetRoot:    req.ShardRoot,
		ObjectRoot:    req.ShardObjectRoot,
		Format:        req.Format,
		Compress:      req.Compress,
		ShardMaxBytes: req.ShardMaxBytes,
		PlanFile:      req.PlanFile,
		Pool:          s.Pool,
	})
	if err != nil {
		writeOpError(w, err)
		return
	}
	info := datasetops.Info{
		Dataset:    result.Dataset,
		SQLitePath: result.SQLitePath,
		ShardCount: result.ShardCount,
	}
	writeOK(w, newDatasetResponse(info))
}

func (s *Server) getDataset(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	info, err := datasetops.LoadInfoByUID(r.Context(), s.DBDir, uid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeError(w, http.StatusNotFound, "dataset not found")
			return
		}
		writeOpError(w, err)
		return
	}
	writeOK(w, newDatasetResponse(*info))
}

func (s *Server) listDatasetFiles(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	info, err := datasetops.LoadInfoByUID(r.Context(), s.DBDir, uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "dataset not found")
		return
	}
	dsDB, err := db.OpenDatasetSQLite(info.SQLitePath, true)
	if err != nil {
		writeOpError(w, err)
		return
	}
	defer dsDB.Close()

	store := dataset.NewDatasetStore(dsDB)
	if wantsPage(r) {
		limit, offset := queryPage(r)
		files, total, err := store.ListFilesPage(r.Context(), info.Dataset.ID, limit, offset)
		if err != nil {
			writeOpError(w, err)
			return
		}
		if files == nil {
			files = []*dataset.File{}
		}
		writePage(w, files, total, limit, offset)
		return
	}
	files, err := store.ListFiles(r.Context(), info.Dataset.ID)
	if err != nil {
		writeOpError(w, err)
		return
	}
	if files == nil {
		files = []*dataset.File{}
	}
	writeOK(w, files)
}

type datasetShardSegment struct {
	FilePath string `json:"file_path"`
	Offset   int64  `json:"offset"`
	Size     int64  `json:"size"`
	Csize    int64  `json:"csize"`
}

type datasetShardResponse struct {
	ID           int                   `json:"id"`
	Seq          int                   `json:"seq"`
	FilePath     string                `json:"file_path"`
	FileSize     int64                 `json:"file_size"`
	Type         string                `json:"type"`
	State        string                `json:"state"`
	Checksum     string                `json:"checksum"`
	Metadata     map[string]any        `json:"metadata,omitempty"`
	Segments     []datasetShardSegment `json:"segments"`
	SegmentCount int                   `json:"segment_count"`
}

type datasetShardDetailResponse struct {
	datasetShardResponse
	Replicas []replicaResponse `json:"replicas"`
}

type datasetShardSummary struct {
	ID           int    `json:"id"`
	Seq          int    `json:"seq"`
	FilePath     string `json:"file_path"`
	FileSize     int64  `json:"file_size"`
	Type         string `json:"type"`
	State        string `json:"state"`
	Checksum     string `json:"checksum"`
	SegmentCount int    `json:"segment_count"`
	ReplicaCount int    `json:"replica_count"`
}

func (s *Server) listDatasetShards(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	info, err := datasetops.LoadInfoByUID(r.Context(), s.DBDir, uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "dataset not found")
		return
	}
	if wantsPage(r) || r.URL.Query().Has("state") {
		dsDB, err := db.OpenDatasetSQLite(info.SQLitePath, true)
		if err != nil {
			writeOpError(w, err)
			return
		}
		defer dsDB.Close()
		limit, offset := queryPage(r)
		store := shard.NewDatasetStore(dsDB)
		shards, total, err := store.ListShardsPage(r.Context(), info.Dataset.ID,
			r.URL.Query().Get("state"), limit, offset)
		if err != nil {
			writeOpError(w, err)
			return
		}
		ids := make([]int, len(shards))
		for i, sh := range shards {
			ids[i] = sh.ID
		}
		segCounts, err := store.CountSegmentsByShards(r.Context(), ids)
		if err != nil {
			writeOpError(w, err)
			return
		}
		repCounts, err := store.CountReplicasByShards(r.Context(), ids)
		if err != nil {
			writeOpError(w, err)
			return
		}
		out := make([]datasetShardSummary, 0, len(shards))
		for _, sh := range shards {
			out = append(out, datasetShardSummary{
				ID: sh.ID, Seq: sh.Seq, FilePath: sh.FilePath, FileSize: sh.FileSize,
				Type: sh.Type, State: sh.State, Checksum: sh.Checksum,
				SegmentCount: segCounts[sh.ID], ReplicaCount: repCounts[sh.ID],
			})
		}
		writePage(w, out, total, limit, offset)
		return
	}
	out, err := datasetShards(r, info)
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, out)
}

func datasetShards(r *http.Request, info *datasetops.Info) ([]datasetShardResponse, error) {
	dsDB, err := db.OpenDatasetSQLite(info.SQLitePath, true)
	if err != nil {
		return nil, err
	}
	defer dsDB.Close()

	store := shard.NewDatasetStore(dsDB)
	shards, err := store.FindByDataset(r.Context(), info.Dataset.ID)
	if err != nil {
		return nil, err
	}
	out := make([]datasetShardResponse, 0, len(shards))
	for _, sh := range shards {
		infos, err := store.ListUnpackInfo(r.Context(), sh.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, newDatasetShardResponse(sh, infos))
	}
	return out, nil
}

func newDatasetShardResponse(sh *shard.Shard, infos []shard.UnpackInfo) datasetShardResponse {
	segs := make([]datasetShardSegment, len(infos))
	for i, seg := range infos {
		segs[i] = datasetShardSegment{
			FilePath: seg.FilePath,
			Offset:   seg.Offset,
			Size:     seg.Size,
			Csize:    seg.Csize,
		}
	}
	return datasetShardResponse{
		ID:           sh.ID,
		Seq:          sh.Seq,
		FilePath:     sh.FilePath,
		FileSize:     sh.FileSize,
		Type:         sh.Type,
		State:        sh.State,
		Checksum:     sh.Checksum,
		Metadata:     sh.Metadata,
		Segments:     segs,
		SegmentCount: len(segs),
	}
}

// openDatasetByUID resolves a dataset under the WebUI --db-dir and opens its
// SQLite read-only. Callers must close the returned *sql.DB.
func (s *Server) openDatasetByUID(ctx context.Context, uid string) (*datasetops.Info, *sql.DB, error) {
	info, err := datasetops.LoadInfoByUID(ctx, s.DBDir, uid)
	if err != nil {
		return nil, nil, err
	}
	dsDB, err := db.OpenDatasetSQLite(info.SQLitePath, true)
	if err != nil {
		return nil, nil, err
	}
	return info, dsDB, nil
}

func (s *Server) getDatasetShard(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	seq, err := pathIntAllowZero(r, "seq")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, dsDB, err := s.openDatasetByUID(r.Context(), uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "dataset not found")
		return
	}
	defer dsDB.Close()

	store := shard.NewDatasetStore(dsDB)
	sh, err := store.FindBySeq(r.Context(), info.Dataset.ID, seq)
	if err != nil {
		writeError(w, http.StatusNotFound, "shard not found")
		return
	}
	infos, err := store.ListUnpackInfo(r.Context(), sh.ID)
	if err != nil {
		writeOpError(w, err)
		return
	}
	replicas, err := store.ListReplicas(r.Context(), sh.ID)
	if err != nil {
		writeOpError(w, err)
		return
	}
	out := datasetShardDetailResponse{
		datasetShardResponse: newDatasetShardResponse(sh, infos),
		Replicas:             make([]replicaResponse, 0, len(replicas)),
	}
	for _, rep := range replicas {
		out.Replicas = append(out.Replicas, newDatasetReplicaResponse(rep))
	}
	writeOK(w, out)
}

func (s *Server) listDatasetShardSegments(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	seq, err := pathIntAllowZero(r, "seq")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, dsDB, err := s.openDatasetByUID(r.Context(), uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "dataset not found")
		return
	}
	defer dsDB.Close()

	store := shard.NewDatasetStore(dsDB)
	sh, err := store.FindBySeq(r.Context(), info.Dataset.ID, seq)
	if err != nil {
		writeError(w, http.StatusNotFound, "shard not found")
		return
	}
	infos, err := store.ListUnpackInfo(r.Context(), sh.ID)
	if err != nil {
		writeOpError(w, err)
		return
	}
	limit, offset := queryPage(r)
	total := len(infos)
	start := offset
	if start > total {
		start = total
	}
	end := start + limit
	if end > total {
		end = total
	}
	items := make([]datasetShardSegment, 0, end-start)
	for _, seg := range infos[start:end] {
		items = append(items, datasetShardSegment{
			FilePath: seg.FilePath,
			Offset:   seg.Offset,
			Size:     seg.Size,
			Csize:    seg.Csize,
		})
	}
	writePage(w, items, total, limit, offset)
}

type addDatasetReplicaRequest struct {
	MetadataDir string `json:"metadata_dir"`
}

func (s *Server) addDatasetReplica(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req addDatasetReplicaRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if req.MetadataDir == "" {
		writeError(w, http.StatusBadRequest, "metadata_dir is required")
		return
	}
	n, err := datasetops.AddReplica(r.Context(), dataset.DBPath(s.DBDir, uid), req.MetadataDir)
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, map[string]any{"replicas": n})
}

func (s *Server) deleteDatasetReplica(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	seq, err := pathIntAllowZero(r, "seq")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	replicaID, err := pathID64(r, "replicaID")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	info, err := datasetops.LoadInfoByUID(r.Context(), s.DBDir, uid)
	if err != nil {
		writeError(w, http.StatusNotFound, "dataset not found")
		return
	}
	if info.Dataset.Status == "built" {
		writeError(w, http.StatusConflict, "dataset is built; replica records are build-stage only")
		return
	}
	dsDB, err := db.OpenDatasetSQLite(info.SQLitePath, false)
	if err != nil {
		writeOpError(w, err)
		return
	}
	defer dsDB.Close()

	store := shard.NewDatasetStore(dsDB)
	sh, err := store.FindBySeq(r.Context(), info.Dataset.ID, seq)
	if err != nil {
		writeError(w, http.StatusNotFound, "shard not found")
		return
	}
	replicas, err := store.ListReplicas(r.Context(), sh.ID)
	if err != nil {
		writeOpError(w, err)
		return
	}
	found := false
	for _, rep := range replicas {
		if int64(rep.ID) == replicaID {
			found = true
			break
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "replica not found")
		return
	}
	if err := store.DeleteReplica(r.Context(), int(replicaID)); err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, map[string]any{"removed": 1})
}

func (s *Server) importDatasetShard(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		MetadataDir string `json:"metadata_dir"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.MetadataDir == "" {
		writeError(w, http.StatusBadRequest, "metadata_dir is required")
		return
	}
	res, err := datasetops.ImportShardWithOptions(r.Context(), dataset.DBPath(s.DBDir, uid),
		req.MetadataDir, datasetops.ImportOptions{Pool: s.Pool})
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, map[string]any{
		"dataset_uid": res.DatasetUID, "shards": res.Shards, "replicas": res.Replicas,
	})
}

func (s *Server) markDatasetBuilt(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if err := dataset.ValidateUID(uid); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ds, count, err := datasetops.MarkBuiltWithOptions(r.Context(), dataset.DBPath(s.DBDir, uid),
		datasetops.MarkBuiltOptions{Pool: s.Pool})
	if err != nil {
		writeOpError(w, err)
		return
	}
	writeOK(w, map[string]any{
		"uid":         ds.UID,
		"status":      "built",
		"shard_count": count,
	})
}
