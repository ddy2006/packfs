package handler

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/ddy2006/packfs/cmd/webui/job"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/shard"
)

const (
	errorCodeJobBusy        = "JOB_BUSY"
	errorCodeJobUnavailable = "JOB_UNAVAILABLE"
)

type createJobRequest struct {
	Type           string            `json:"type"`
	RootDir        string            `json:"root_dir"`
	Name           string            `json:"name"`
	ShardRoot      string            `json:"shard_root"`
	PlanFile       string            `json:"plan_file"`
	Format         string            `json:"format"`
	Compress       string            `json:"compress"`
	ShardMaxBytes  int64             `json:"shard_max_bytes"`
	ShardSortRegex string            `json:"shard_sort_regex"`
	ShardSortIndex string            `json:"shard_sort_index"`
	GroupRegex     string            `json:"group_regex"`
	GroupIndex     int               `json:"group_index"`
	GroupSize      int               `json:"group_size"`
	VerifyChecksum *bool             `json:"verify_checksum"`
	Export         bool              `json:"export"`
	Arcset         *createArcsetSpec `json:"arcset"`
}

type createArcsetSpec struct {
	Name              string `json:"name"`
	TargetRoot        string `json:"target_root"`
	EC                string `json:"ec"`
	Groups            int    `json:"groups"`
	Layout            string `json:"layout"`
	PartitionWidth    int    `json:"partition_width"`
	SeqWidth          int    `json:"seq_width"`
	PartitionCapacity string `json:"partition_capacity"`
	ShardMaxBytes     int64  `json:"shard_max_bytes"`
}

func (s *Server) createJob(w http.ResponseWriter, r *http.Request) {
	var req createJobRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	steps, err := validateJobRequest(&req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.JobRun == nil {
		writeErrorCode(w, http.StatusServiceUnavailable, errorCodeJobUnavailable,
			"job runner is not configured")
		return
	}
	if req.Type == "full_pipeline" && !s.requirePG(w) {
		return
	}

	j, err := s.Jobs.Start(req.Type, jobParams(&req), steps, s.JobRun)
	if err != nil {
		if errors.Is(err, job.ErrBusy) {
			writeErrorCode(w, http.StatusConflict, errorCodeJobBusy, err.Error())
			return
		}
		writeOpError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ok": true,
		"data": map[string]any{
			"job_id": j.ID(),
			"status": job.StatusRunning,
		},
	})
}

func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.Jobs.List())
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	v, err := s.Jobs.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	writeOK(w, v)
}

func (s *Server) jobLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid offset")
			return
		}
		offset = v
	}
	lines, next, dropped, err := s.Jobs.Logs(id, offset)
	if err != nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	writeOK(w, map[string]any{
		"lines":       lines,
		"next_offset": next,
		"dropped":     dropped,
	})
}

func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Jobs.Cancel(id); err != nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	v, err := s.Jobs.Get(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "job not found")
		return
	}
	writeOK(w, v)
}

func validateJobRequest(req *createJobRequest) ([]string, error) {
	if req.Type != "dataset_pipeline" && req.Type != "full_pipeline" {
		return nil, fmt.Errorf("type must be dataset_pipeline or full_pipeline")
	}
	if req.RootDir == "" {
		return nil, fmt.Errorf("root_dir is required")
	}
	if !filepath.IsAbs(req.RootDir) {
		return nil, fmt.Errorf("root_dir must be an absolute path")
	}
	st, err := os.Stat(req.RootDir)
	if err != nil {
		return nil, fmt.Errorf("root_dir: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("root_dir is not a directory")
	}
	if req.ShardRoot != "" && !filepath.IsAbs(req.ShardRoot) {
		return nil, fmt.Errorf("shard_root must be an absolute path")
	}
	if req.PlanFile != "" && !filepath.IsAbs(req.PlanFile) {
		return nil, fmt.Errorf("plan_file must be an absolute path")
	}
	if req.ShardMaxBytes < 0 {
		return nil, fmt.Errorf("shard_max_bytes must not be negative")
	}
	if req.Format != "" {
		if err := shard.ValidateFormat(req.Format); err != nil {
			return nil, err
		}
	}
	if req.Compress != "" {
		if err := shard.ValidateCompress(req.Compress); err != nil {
			return nil, err
		}
	}

	ecCfg := ec.Config{}
	if req.Type == "full_pipeline" {
		if req.Arcset == nil {
			return nil, fmt.Errorf("full_pipeline requires arcset")
		}
		a := req.Arcset
		if a.Name == "" {
			return nil, fmt.Errorf("arcset.name is required")
		}
		if a.TargetRoot == "" {
			return nil, fmt.Errorf("arcset.target_root is required")
		}
		if !filepath.IsAbs(a.TargetRoot) {
			return nil, fmt.Errorf("arcset.target_root must be an absolute path")
		}
		if a.EC == "" {
			return nil, fmt.Errorf("arcset.ec is required")
		}
		ecCfg, err = ec.ParseConfig(a.EC)
		if err != nil {
			return nil, err
		}
		if err := ecCfg.Validate(); err != nil {
			return nil, err
		}
		capacity, err := arcsetops.ParseBytes(a.PartitionCapacity)
		if err != nil || capacity <= 0 {
			return nil, fmt.Errorf("invalid arcset.partition_capacity")
		}
		if a.Groups == 0 {
			a.Groups = 1
		}
		if a.Groups < 0 {
			return nil, fmt.Errorf("arcset.groups must not be negative")
		}
		if a.ShardMaxBytes < 0 {
			return nil, fmt.Errorf("arcset.shard_max_bytes must not be negative")
		}
	}

	steps := []string{
		"dataset.create",
		"dataset.pack",
		"dataset.import",
		"dataset.mark_built",
		"dataset.verify",
	}
	if req.Type == "dataset_pipeline" {
		return steps, nil
	}

	steps = append(steps,
		"arcset.create",
		"arcset.append",
		"arcset.import_data",
	)
	if ecCfg.M > 0 {
		steps = append(steps,
			"stripe.pad",
			"arcset.import_pad",
			"stripe.ec",
			"arcset.import_ec",
		)
	}
	steps = append(steps, "stripe.validate", "arcset.complete")
	if req.Export {
		steps = append(steps, "arcset.export")
	}
	return steps, nil
}

func jobParams(req *createJobRequest) map[string]any {
	p := map[string]any{
		"type":             req.Type,
		"root_dir":         req.RootDir,
		"name":             req.Name,
		"shard_root":       req.ShardRoot,
		"plan_file":        req.PlanFile,
		"format":           req.Format,
		"compress":         req.Compress,
		"shard_max_bytes":  req.ShardMaxBytes,
		"shard_sort_regex": req.ShardSortRegex,
		"shard_sort_index": req.ShardSortIndex,
		"group_regex":      req.GroupRegex,
		"group_index":      req.GroupIndex,
		"group_size":       req.GroupSize,
		"verify_checksum":  req.verifyChecksum(),
		"export":           req.Export,
	}
	if req.Arcset != nil {
		p["arcset"] = map[string]any{
			"name":               req.Arcset.Name,
			"target_root":        req.Arcset.TargetRoot,
			"ec":                 req.Arcset.EC,
			"groups":             req.Arcset.Groups,
			"layout":             req.Arcset.Layout,
			"partition_width":    req.Arcset.PartitionWidth,
			"seq_width":          req.Arcset.SeqWidth,
			"partition_capacity": req.Arcset.PartitionCapacity,
			"shard_max_bytes":    req.Arcset.ShardMaxBytes,
		}
	}
	return p
}

func (req *createJobRequest) verifyChecksum() bool {
	if req.VerifyChecksum == nil {
		return true
	}
	return *req.VerifyChecksum
}
