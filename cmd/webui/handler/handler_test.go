package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/datasetops"
)

type apiEnvelope struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Code  string          `json:"code"`
	Error string          `json:"error"`
}

func doJSON(t *testing.T, mux *http.ServeMux, method, path string, body any) (int, apiEnvelope) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var env apiEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return rec.Code, env
}

func TestCreateDatasetWithPlanFile(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	planFile := filepath.Join(tmp, "plan.tsv")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.dat", "b.dat"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("0123456789"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	plan := `# packfs-plan v1
shard_name	file_path	offset	size
custom.tar.zst	a.dat	0	0
custom.tar.zst	b.dat	0	0
`
	if err := os.WriteFile(planFile, []byte(plan), 0644); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	New(nil, dbDir).RegisterRoutes(mux)
	code, env := doJSON(t, mux, http.MethodPost, "/api/datasets", map[string]any{
		"root_dir":        src,
		"name":            "plan-ds",
		"plan_file":       planFile,
		"format":          "tar",
		"compress":        "zstd",
		"shard_root":      filepath.Join(tmp, "shards"),
		"shard_max_bytes": 4096,
	})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("create dataset: code=%d body=%+v", code, env)
	}
	var created struct {
		UID        string `json:"uid"`
		ShardCount int    `json:"shard_count"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil {
		t.Fatal(err)
	}
	if created.ShardCount != 1 || created.UID == "" {
		t.Fatalf("unexpected dataset: %+v", created)
	}
	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("list shards: code=%d body=%+v", code, env)
	}
	var shards []struct {
		FilePath string `json:"file_path"`
	}
	if err := json.Unmarshal(env.Data, &shards); err != nil || len(shards) != 1 {
		t.Fatalf("shards=%+v err=%v", shards, err)
	}
	if shards[0].FilePath != "custom.tar.zst" {
		t.Fatalf("logical path = %q", shards[0].FilePath)
	}
}

func TestDatasetEndpointsWithoutPostgres(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.dat", "b.dat"} {
		if err := os.WriteFile(filepath.Join(src, name), bytes.Repeat([]byte("x"), 1024), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	New(nil, dbDir).RegisterRoutes(mux)

	code, env := doJSON(t, mux, http.MethodPost, "/api/datasets", map[string]any{
		"root_dir":        src,
		"name":            "test-ds",
		"shard_root":      shardDir,
		"format":          "bin",
		"shard_max_bytes": 4096,
	})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("create dataset: code=%d body=%+v", code, env)
	}
	var created struct {
		UID        string `json:"uid"`
		Status     string `json:"status"`
		ShardCount int    `json:"shard_count"`
		SQLitePath string `json:"sqlite_path"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil {
		t.Fatal(err)
	}
	if created.UID == "" || created.Status != "building" || created.ShardCount == 0 {
		t.Fatalf("unexpected dataset plan: %+v", created)
	}
	if _, err := os.Stat(created.SQLitePath); err != nil {
		t.Fatalf("dataset sqlite missing: %v", err)
	}
	if _, _, err := datasetops.BuildAll(context.Background(), created.SQLitePath); err != nil {
		t.Fatalf("build dataset: %v", err)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("list datasets: code=%d body=%+v", code, env)
	}
	var list []map[string]any
	if err := json.Unmarshal(env.Data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["uid"] != created.UID {
		t.Fatalf("unexpected dataset list: %+v", list)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("list shards: code=%d body=%+v", code, env)
	}
	var shards []map[string]any
	if err := json.Unmarshal(env.Data, &shards); err != nil {
		t.Fatal(err)
	}
	if len(shards) != created.ShardCount {
		t.Fatalf("shards=%d, want %d", len(shards), created.ShardCount)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/files?limit=1&offset=0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("paged files: code=%d body=%+v", code, env)
	}
	var filePage struct {
		Items  []any `json:"items"`
		Total  int   `json:"total"`
		Limit  int   `json:"limit"`
		Offset int   `json:"offset"`
	}
	if err := json.Unmarshal(env.Data, &filePage); err != nil {
		t.Fatal(err)
	}
	if len(filePage.Items) != 1 || filePage.Total != 2 || filePage.Limit != 1 {
		t.Fatalf("unexpected file page: %+v", filePage)
	}

	code, env = doJSON(t, mux, http.MethodGet,
		"/api/datasets/"+created.UID+"/shards?state=packed&limit=1&offset=0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("paged shards: code=%d body=%+v", code, env)
	}
	var shardPage struct {
		Items []struct {
			State        string `json:"state"`
			SegmentCount int    `json:"segment_count"`
			ReplicaCount int    `json:"replica_count"`
		} `json:"items"`
		Total  int `json:"total"`
		Limit  int `json:"limit"`
		Offset int `json:"offset"`
	}
	if err := json.Unmarshal(env.Data, &shardPage); err != nil {
		t.Fatal(err)
	}
	if len(shardPage.Items) != 1 || shardPage.Total != created.ShardCount ||
		shardPage.Items[0].State != "packed" || shardPage.Items[0].SegmentCount == 0 {
		t.Fatalf("unexpected shard page: %+v", shardPage)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards/0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("shard detail: code=%d body=%+v", code, env)
	}
	var shardDetail struct {
		Seq          int `json:"seq"`
		SegmentCount int `json:"segment_count"`
		Replicas     []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
		} `json:"replicas"`
	}
	if err := json.Unmarshal(env.Data, &shardDetail); err != nil {
		t.Fatal(err)
	}
	if shardDetail.Seq != 0 || shardDetail.SegmentCount == 0 || len(shardDetail.Replicas) == 0 {
		t.Fatalf("unexpected shard detail: %+v", shardDetail)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards/0/segments?limit=1&offset=0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("shard segments: code=%d body=%+v", code, env)
	}
	var segmentPage struct {
		Items  []any `json:"items"`
		Total  int   `json:"total"`
		Limit  int   `json:"limit"`
		Offset int   `json:"offset"`
	}
	if err := json.Unmarshal(env.Data, &segmentPage); err != nil {
		t.Fatal(err)
	}
	if len(segmentPage.Items) != 1 || segmentPage.Total != shardDetail.SegmentCount ||
		segmentPage.Limit != 1 || segmentPage.Offset != 0 {
		t.Fatalf("unexpected segment page: %+v (segments=%d)", segmentPage, shardDetail.SegmentCount)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards/99", nil)
	if code != http.StatusNotFound || env.OK {
		t.Fatalf("missing shard: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets", nil)
	if code != http.StatusServiceUnavailable || env.OK || env.Code != errorCodeUnavailable {
		t.Fatalf("arcsets without PG: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/fs/fsck", map[string]any{
		"dataset_uid": created.UID,
	})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("fsck dataset: code=%d body=%+v", code, env)
	}
	var report struct {
		OK     bool `json:"ok"`
		Shards int  `json:"shards"`
	}
	if err := json.Unmarshal(env.Data, &report); err != nil {
		t.Fatal(err)
	}
	if !report.OK || report.Shards == 0 {
		t.Fatalf("unexpected fsck report: %+v", report)
	}
}
