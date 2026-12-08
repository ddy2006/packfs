// Package handler provides HTTP REST handlers for the packfs WebUI.
package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/ddy2006/packfs/cmd/webui/job"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sirupsen/logrus"
)

// JobRunFunc executes one workflow job. It is injected by main after the
// pipeline is constructed; tests can replace it with a fake.
type JobRunFunc func(context.Context, *job.Job) error

// Server holds the HTTP handler dependencies.
type Server struct {
	Pool   *pgxpool.Pool
	DBDir  string
	Jobs   *job.Manager
	JobRun JobRunFunc
}

// New creates an API server. Pool may be nil when PostgreSQL is not
// configured; dataset endpoints still work.
func New(pool *pgxpool.Pool, dbDir string) *Server {
	if dbDir == "" {
		dbDir = dataset.DefaultDBDir()
	}
	return &Server{
		Pool:  pool,
		DBDir: dbDir,
		Jobs:  job.NewManager(0),
	}
}

// RegisterRoutes registers all API routes on the mux.
func (s *Server) RegisterRoutes(mux *http.ServeMux) {
	// Health
	mux.HandleFunc("GET /api/health", s.health)

	// Jobs
	mux.HandleFunc("POST /api/jobs", s.createJob)
	mux.HandleFunc("GET /api/jobs", s.listJobs)
	mux.HandleFunc("GET /api/jobs/{id}", s.getJob)
	mux.HandleFunc("GET /api/jobs/{id}/logs", s.jobLogs)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.cancelJob)

	// Datasets
	mux.HandleFunc("GET /api/datasets", s.listDatasets)
	mux.HandleFunc("POST /api/datasets", s.createDataset)
	mux.HandleFunc("GET /api/datasets/{uid}", s.getDataset)
	mux.HandleFunc("GET /api/datasets/{uid}/files", s.listDatasetFiles)
	mux.HandleFunc("GET /api/datasets/{uid}/shards", s.listDatasetShards)
	mux.HandleFunc("GET /api/datasets/{uid}/shards/{seq}", s.getDatasetShard)
	mux.HandleFunc("GET /api/datasets/{uid}/shards/{seq}/segments", s.listDatasetShardSegments)
	mux.HandleFunc("POST /api/datasets/{uid}/mark-built", s.markDatasetBuilt)
	mux.HandleFunc("POST /api/datasets/{uid}/import-shard", s.importDatasetShard)
	mux.HandleFunc("POST /api/datasets/{uid}/add-replica", s.addDatasetReplica)
	mux.HandleFunc("DELETE /api/datasets/{uid}/shards/{seq}/replicas/{replicaID}", s.deleteDatasetReplica)

	// Arcsets
	mux.HandleFunc("GET /api/arcsets", s.listArcsets)
	mux.HandleFunc("POST /api/arcsets", s.createArcset)
	mux.HandleFunc("GET /api/arcsets/{id}", s.getArcset)
	mux.HandleFunc("GET /api/arcsets/{id}/datasets", s.listArcsetDatasets)
	mux.HandleFunc("POST /api/arcsets/{id}/append", s.appendDataset)
	mux.HandleFunc("POST /api/arcsets/{id}/import-data-shard", s.importArcsetDataShard)
	mux.HandleFunc("POST /api/arcsets/{id}/import-parity", s.importArcsetParity)
	mux.HandleFunc("POST /api/arcsets/{id}/import-recovered", s.importArcsetRecovered)
	mux.HandleFunc("POST /api/arcsets/{id}/add-replica", s.addArcsetReplica)
	mux.HandleFunc("DELETE /api/arcsets/{id}/shards/{shardID}/replicas/{replicaID}", s.deleteArcsetReplica)
	mux.HandleFunc("POST /api/arcsets/{id}/validate", s.validateArcset)
	mux.HandleFunc("POST /api/arcsets/{id}/complete", s.completeArcset)
	mux.HandleFunc("POST /api/arcsets/{id}/expand", s.expandArcset)
	mux.HandleFunc("POST /api/arcsets/{id}/export", s.exportArcset)
	mux.HandleFunc("GET /api/arcsets/{id}/shards", s.listArcsetShards)
	mux.HandleFunc("GET /api/arcsets/{id}/shards/{shardID}", s.getArcsetShard)
	mux.HandleFunc("GET /api/arcsets/{id}/stripes", s.listArcsetStripes)
	mux.HandleFunc("GET /api/arcsets/{id}/stripes/{group}/{seq}", s.getArcsetStripe)
	mux.HandleFunc("GET /api/arcsets/{id}/plan", s.arcsetPlan)

	// FUSE mounts and integrity checks
	mux.HandleFunc("GET /api/fs/mounts", s.listMounts)
	mux.HandleFunc("POST /api/fs/fsck", s.fsck)
}

// ====== Helpers ======

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOK(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": data})
}

const (
	errorCodeBadRequest  = "BAD_REQUEST"
	errorCodeNotFound    = "NOT_FOUND"
	errorCodeConflict    = "CONFLICT"
	errorCodeUnavailable = "PG_UNAVAILABLE"
	errorCodeInternal    = "INTERNAL"
)

func defaultErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return errorCodeBadRequest
	case http.StatusNotFound:
		return errorCodeNotFound
	case http.StatusConflict:
		return errorCodeConflict
	case http.StatusServiceUnavailable:
		return errorCodeUnavailable
	default:
		return errorCodeInternal
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeErrorCode(w, status, defaultErrorCode(status), msg)
}

func writeErrorCode(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "code": code, "error": msg})
}

func writeOpError(w http.ResponseWriter, err error) {
	logrus.Errorf("api error: %+v", err)
	writeErrorCode(w, http.StatusInternalServerError, errorCodeInternal, err.Error())
}

type pageResponse struct {
	Items  any `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func writePage(w http.ResponseWriter, items any, total, limit, offset int) {
	writeOK(w, pageResponse{Items: items, Total: total, Limit: limit, Offset: offset})
}

// wantsPage reports whether the caller asked for the paginated response.
// Callers that omit limit/offset receive the array shape.
func wantsPage(r *http.Request) bool {
	q := r.URL.Query()
	return q.Has("limit") || q.Has("offset")
}

func (s *Server) requirePG(w http.ResponseWriter) bool {
	if s.Pool == nil {
		writeErrorCode(w, http.StatusServiceUnavailable, errorCodeUnavailable,
			"PostgreSQL is not configured; set PACKFS_PG_URL")
		return false
	}
	return true
}

func pathID64(r *http.Request, name string) (int64, error) {
	s := r.PathValue(name)
	if s == "" {
		return 0, fmt.Errorf("missing path parameter: %s", name)
	}
	id, err := strconv.ParseInt(s, 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return id, nil
}

// pathIntAllowZero parses a non-negative integer path parameter. Dataset-local
// shard sequences start at zero, so pathID64 cannot be used for them.
func pathIntAllowZero(r *http.Request, name string) (int, error) {
	s := r.PathValue(name)
	if s == "" {
		return 0, fmt.Errorf("missing path parameter: %s", name)
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return v, nil
}

// queryPage returns limit/offset for endpoints that accept pagination. The
// default page size is intentionally small because dataset file and segment
// lists can be very large.
func queryPage(r *http.Request) (limit, offset int) {
	limit = 200
	if s := r.URL.Query().Get("limit"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			limit = v
		}
	}
	if limit > 1000 {
		limit = 1000
	}
	if s := r.URL.Query().Get("offset"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			offset = v
		}
	}
	return limit, offset
}

// queryIntPtr parses an optional non-negative integer query parameter.
func queryIntPtr(r *http.Request, name string) (*int, error) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return nil, fmt.Errorf("invalid %s", name)
	}
	return &v, nil
}

func decodeJSON(r *http.Request, v any) error {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	return nil
}

// ====== Health ======

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	pgOK := false
	if s.Pool != nil {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		pgOK = s.Pool.Ping(ctx) == nil
	}
	writeOK(w, map[string]any{
		"status":         "ok",
		"postgres":       pgOK,
		"dataset_db_dir": s.DBDir,
	})
}
