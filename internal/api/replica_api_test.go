package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestDatasetReplicaEndpoints(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	shardDir := filepath.Join(tmp, "shards")
	for _, dir := range []string{src, dbDir, shardDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), bytes.Repeat([]byte("x"), 1024), 0644); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	NewServer(nil, dbDir).RegisterRoutes(mux)

	_, env := doJSON(t, mux, http.MethodPost, "/api/datasets", map[string]any{
		"root_dir":        src,
		"name":            "replica-ds",
		"target_root":     shardDir,
		"format":          "bin",
		"shard_max_bytes": 4096,
	})
	var created struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(env.Data, &created); err != nil || created.UID == "" {
		t.Fatalf("create dataset: %+v err=%v", env, err)
	}

	metaDir := filepath.Join(tmp, "meta")
	if err := shardmeta.WriteDatasetReplicas(metaDir, []shardmeta.ReplicaRecord{{
		DatasetUID: created.UID,
		DatasetSeq: 0,
		Kind:       "global",
		Root:       shardDir,
		RelPath:    "0000.bin",
		State:      "online",
	}}); err != nil {
		t.Fatal(err)
	}

	code, env := doJSON(t, mux, http.MethodPost,
		"/api/datasets/"+created.UID+"/add-replica", map[string]any{"metadata_dir": metaDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("add replica: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards/0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("shard detail: code=%d body=%+v", code, env)
	}
	var detail struct {
		Replicas []struct {
			ID int64 `json:"id"`
		} `json:"replicas"`
	}
	if err := json.Unmarshal(env.Data, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Replicas) != 1 {
		t.Fatalf("replicas=%d, want 1", len(detail.Replicas))
	}

	code, env = doJSON(t, mux, http.MethodDelete,
		"/api/datasets/"+created.UID+"/shards/0/replicas/"+itoa(detail.Replicas[0].ID), nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("delete replica: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/datasets/"+created.UID+"/shards/0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("shard detail after delete: code=%d body=%+v", code, env)
	}
	if err := json.Unmarshal(env.Data, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Replicas) != 0 {
		t.Fatalf("replicas after delete=%d, want 0", len(detail.Replicas))
	}

	code, env = doJSON(t, mux, http.MethodDelete,
		"/api/datasets/"+created.UID+"/shards/0/replicas/999999", nil)
	if code != http.StatusNotFound || env.OK {
		t.Fatalf("delete missing replica: code=%d body=%+v", code, env)
	}
}
