package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/ecbuild"
	"github.com/ddy2006/packfs/internal/pgtest"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestArcsetEndpointsWithPostgres(t *testing.T) {
	pool := pgtest.Open(t)
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	shardDir := filepath.Join(tmp, "shards")
	arcDir := filepath.Join(tmp, "arc")
	for _, dir := range []string{src, dbDir, shardDir, arcDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 8; i++ {
		if err := os.WriteFile(filepath.Join(src, "f"+string(rune('0'+i))+".dat"),
			bytes.Repeat([]byte("x"), 1024), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	NewServer(pool, dbDir).RegisterRoutes(mux)

	_, env := doJSON(t, mux, http.MethodPost, "/api/datasets", map[string]any{
		"root_dir":        src,
		"name":            "api-pg-ds",
		"target_root":     shardDir,
		"format":          "bin",
		"shard_max_bytes": 4096,
	})
	var ds struct {
		UID string `json:"uid"`
	}
	if err := json.Unmarshal(env.Data, &ds); err != nil || ds.UID == "" {
		t.Fatalf("create dataset: %+v err=%v", env, err)
	}
	if _, _, err := datasetops.BuildAll(context.Background(), dataset.DBPath(dbDir, ds.UID)); err != nil {
		t.Fatalf("build dataset: %v", err)
	}

	_, env = doJSON(t, mux, http.MethodPost, "/api/arcsets", map[string]any{
		"name":               "api-pg-arc",
		"target_root":        arcDir,
		"ec":                 "4+2",
		"groups":             1,
		"layout":             "raid3",
		"partition_capacity": "1GiB",
	})
	var arc struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &arc); err != nil || arc.ID == 0 {
		t.Fatalf("create arcset: %+v err=%v", env, err)
	}

	cases := []struct {
		path string
		body any
		code int
	}{
		{"/api/arcsets/" + itoa(arc.ID) + "/append", map[string]any{"dataset_uid": ds.UID}, http.StatusOK},
		{"/api/arcsets/" + itoa(arc.ID) + "/import-data", map[string]any{}, http.StatusOK},
	}
	for _, tc := range cases {
		code, env := doJSON(t, mux, http.MethodPost, tc.path, tc.body)
		if code != tc.code || !env.OK {
			t.Fatalf("%s: code=%d body=%+v", tc.path, code, env)
		}
	}

	// Data plane: PAD then EC; metadata plane: API import-ec.
	padRes, err := ecbuild.Pad(context.Background(), pool, ecbuild.Options{ArcsetID: arc.ID})
	if err != nil {
		t.Fatalf("pad: %v", err)
	}
	padDir := filepath.Join(tmp, "padmeta")
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	code, env := doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/import-ec",
		map[string]any{"metadata_dir": padDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("import pad: code=%d body=%+v", code, env)
	}
	ecRes, err := ecbuild.EC(context.Background(), pool, ecbuild.Options{ArcsetID: arc.ID})
	if err != nil {
		t.Fatalf("ec: %v", err)
	}
	ecDir := filepath.Join(tmp, "ecmeta")
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/import-ec",
		map[string]any{"metadata_dir": ecDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("import ec: code=%d body=%+v", code, env)
	}
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/api/arcsets/" + itoa(arc.ID) + "/validate", map[string]any{"stage": "all"}},
		{"/api/arcsets/" + itoa(arc.ID) + "/export", map[string]any{}},
	} {
		code, env := doJSON(t, mux, http.MethodPost, tc.path, tc.body)
		if code != http.StatusOK || !env.OK {
			t.Fatalf("%s: code=%d body=%+v", tc.path, code, env)
		}
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID)+"/plan", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("plan: code=%d body=%+v", code, env)
	}
	var plan struct {
		K       int `json:"k"`
		M       int `json:"m"`
		Stripes []struct {
			Data []any `json:"data"`
			EC   []any `json:"ec"`
		} `json:"stripes"`
	}
	if err := json.Unmarshal(env.Data, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.K != 4 || plan.M != 2 || len(plan.Stripes) != 1 {
		t.Fatalf("plan=%+v", plan)
	}
	if len(plan.Stripes[0].Data) != 2 || len(plan.Stripes[0].EC) != 4 {
		t.Fatalf("plan stripe: data=%d ec=%d", len(plan.Stripes[0].Data), len(plan.Stripes[0].EC))
	}

	code, env = doJSON(t, mux, http.MethodPost, "/api/fs/fsck", map[string]any{
		"arcset_id": arc.ID,
		"checksum":  true,
		"ec":        true,
	})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("fsck arcset: code=%d body=%+v", code, env)
	}
	var fsckReport struct {
		OK bool `json:"ok"`
	}
	if err := json.Unmarshal(env.Data, &fsckReport); err != nil || !fsckReport.OK {
		t.Fatalf("fsck report: %+v err=%v", env.Data, err)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID), nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("get arcset: code=%d body=%+v", code, env)
	}
	var detail struct {
		Status   string `json:"status"`
		Health   string `json:"health"`
		Datasets []any  `json:"datasets"`
	}
	if err := json.Unmarshal(env.Data, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Status != "completed" || detail.Health != "ok" || len(detail.Datasets) != 1 {
		t.Fatalf("detail=%+v", detail)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
