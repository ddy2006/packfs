package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ddy2006/packfs/cmd/webui/job"
)

func newJobTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	srv := New(nil, t.TempDir())
	return srv, root
}

func jobRequestBody(root string) map[string]any {
	return map[string]any{
		"type":            "dataset_pipeline",
		"root_dir":        root,
		"shard_max_bytes": 1 << 20,
	}
}

func fullJobRequestBody(root, arcRoot string) map[string]any {
	body := jobRequestBody(root)
	body["type"] = "full_pipeline"
	body["arcset"] = map[string]any{
		"name":               "test-arc",
		"target_root":        arcRoot,
		"ec":                 "4+2",
		"partition_capacity": "1GiB",
		"shard_max_bytes":    1 << 20,
	}
	return body
}

func jobIDFrom(t *testing.T, env apiEnvelope) string {
	t.Helper()
	var data struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode job response: %v", err)
	}
	if data.JobID == "" {
		t.Fatalf("empty job id: %s", env.Data)
	}
	return data.JobID
}

func waitJobStatus(t *testing.T, srv *Server, id, want string) job.View {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		v, err := srv.Jobs.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status == want {
			return v
		}
		if v.Status != job.StatusRunning {
			t.Fatalf("job status = %s (%s), want %s", v.Status, v.Error, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	v, _ := srv.Jobs.Get(id)
	t.Fatalf("timeout waiting for %s; last status=%s", want, v.Status)
	return job.View{}
}

func TestJobAPIStartGetAndBusy(t *testing.T) {
	srv, root := newJobTestServer(t)
	started := make(chan struct{})
	release := make(chan struct{})
	srv.JobRun = func(ctx context.Context, j *job.Job) error {
		close(started)
		<-release
		return nil
	}
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	code, env := doJSON(t, mux, http.MethodPost, "/api/jobs", jobRequestBody(root))
	if code != http.StatusAccepted || !env.OK {
		t.Fatalf("create job: code=%d body=%+v", code, env)
	}
	id := jobIDFrom(t, env)
	<-started

	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs/"+id, nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("get job: code=%d body=%+v", code, env)
	}
	var v job.View
	if err := json.Unmarshal(env.Data, &v); err != nil || v.Status != job.StatusRunning {
		t.Fatalf("unexpected job: %+v err=%v", v, err)
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/jobs", jobRequestBody(root))
	if code != http.StatusConflict || env.Code != errorCodeJobBusy {
		t.Fatalf("busy job: code=%d body=%+v", code, env)
	}

	close(release)
	waitJobStatus(t, srv, id, job.StatusSucceeded)

	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("list jobs: code=%d body=%+v", code, env)
	}
	var list []job.View
	if err := json.Unmarshal(env.Data, &list); err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("unexpected jobs: %+v err=%v", list, err)
	}
}

func TestJobAPIValidationAndUnavailable(t *testing.T) {
	srv, root := newJobTestServer(t)
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	// No runner configured yet.
	code, env := doJSON(t, mux, http.MethodPost, "/api/jobs", jobRequestBody(root))
	if code != http.StatusServiceUnavailable || env.Code != errorCodeJobUnavailable {
		t.Fatalf("unconfigured runner: code=%d body=%+v", code, env)
	}

	srv.JobRun = func(context.Context, *job.Job) error { return nil }
	code, env = doJSON(t, mux, http.MethodPost, "/api/jobs", map[string]any{
		"type":     "dataset_pipeline",
		"root_dir": "relative/path",
	})
	if code != http.StatusBadRequest || env.OK {
		t.Fatalf("relative root: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/jobs", map[string]any{
		"type":      "dataset_pipeline",
		"root_dir":  root,
		"plan_file": "relative.tsv",
	})
	if code != http.StatusBadRequest || env.OK {
		t.Fatalf("relative plan file: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/jobs",
		fullJobRequestBody(root, filepath.Join(t.TempDir(), "arc")))
	if code != http.StatusServiceUnavailable || env.Code != errorCodeUnavailable {
		t.Fatalf("full pipeline without PG: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs/missing", nil)
	if code != http.StatusNotFound || env.OK {
		t.Fatalf("missing job: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs/missing/logs", nil)
	if code != http.StatusNotFound || env.OK {
		t.Fatalf("missing logs: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs/missing/logs?offset=-1", nil)
	if code != http.StatusBadRequest || env.OK {
		t.Fatalf("invalid offset: code=%d body=%+v", code, env)
	}
}

func TestJobAPICancelAndLogs(t *testing.T) {
	srv, root := newJobTestServer(t)
	started := make(chan struct{})
	srv.JobRun = func(ctx context.Context, j *job.Job) error {
		j.Log("job started")
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	mux := http.NewServeMux()
	srv.RegisterRoutes(mux)

	code, env := doJSON(t, mux, http.MethodPost, "/api/jobs", jobRequestBody(root))
	if code != http.StatusAccepted || !env.OK {
		t.Fatalf("create job: code=%d body=%+v", code, env)
	}
	id := jobIDFrom(t, env)
	<-started

	code, env = doJSON(t, mux, http.MethodGet, "/api/jobs/"+id+"/logs?offset=0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("logs: code=%d body=%+v", code, env)
	}
	var logs struct {
		Lines      []string `json:"lines"`
		NextOffset int      `json:"next_offset"`
		Dropped    bool     `json:"dropped"`
	}
	if err := json.Unmarshal(env.Data, &logs); err != nil || len(logs.Lines) != 1 || logs.Lines[0] != "job started" {
		t.Fatalf("unexpected logs: %+v err=%v", logs, err)
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/jobs/"+id+"/cancel", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("cancel: code=%d body=%+v", code, env)
	}
	var v job.View
	if err := json.Unmarshal(env.Data, &v); err != nil || v.Status != job.StatusCanceled {
		t.Fatalf("unexpected canceled job: %+v err=%v", v, err)
	}
}

func TestJobParamsPlanFile(t *testing.T) {
	p := jobParams(&createJobRequest{PlanFile: "/data/plan.tsv"})
	if p["plan_file"] != "/data/plan.tsv" {
		t.Fatalf("plan_file = %v", p["plan_file"])
	}
}

func TestFullPipelineDerivesShardMaxFromArcset(t *testing.T) {
	root := t.TempDir()
	req := &createJobRequest{
		Type: "full_pipeline", RootDir: root,
		Arcset: &createArcsetSpec{
			Name: "arc", TargetRoot: root, EC: "4+2",
			PartitionCapacity: "1GiB", ShardMaxBytes: 1 << 20,
		},
	}
	if _, err := validateJobRequest(req); err != nil {
		t.Fatal(err)
	}
	if req.ShardMaxBytes != 1<<20 {
		t.Fatalf("derived shard_max_bytes=%d, want %d", req.ShardMaxBytes, 1<<20)
	}
}

func TestFullPipelineStepsIncludeComplete(t *testing.T) {
	root := t.TempDir()
	for _, ec := range []string{"4", "4+2"} {
		req := &createJobRequest{
			Type: "full_pipeline", RootDir: root, Export: true, ShardMaxBytes: 1 << 20,
			Arcset: &createArcsetSpec{
				Name: "arc", TargetRoot: root, EC: ec,
				PartitionCapacity: "1GiB", ShardMaxBytes: 1 << 20,
			},
		}
		steps, err := validateJobRequest(req)
		if err != nil {
			t.Fatalf("ec=%s: %v", ec, err)
		}
		complete, export := -1, -1
		for i, name := range steps {
			switch name {
			case "arcset.complete":
				complete = i
			case "arcset.export":
				export = i
			}
		}
		if complete < 0 {
			t.Fatalf("ec=%s: arcset.complete missing from %v", ec, steps)
		}
		if export < 0 || complete > export {
			t.Fatalf("ec=%s: complete=%d export=%d steps=%v", ec, complete, export, steps)
		}
	}
}
