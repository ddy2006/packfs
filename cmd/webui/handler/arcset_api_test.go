package handler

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
	New(pool, dbDir).RegisterRoutes(mux)

	_, env := doJSON(t, mux, http.MethodPost, "/api/datasets", map[string]any{
		"root_dir":        src,
		"name":            "api-pg-ds",
		"shard_root":      shardDir,
		"format":          "bin",
		"shard_max_bytes": 4096,
	})
	var ds struct {
		UID        string `json:"uid"`
		ShardCount int    `json:"shard_count"`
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
		"shard_max_bytes":    4096,
	})
	var arc struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(env.Data, &arc); err != nil || arc.ID == 0 {
		t.Fatalf("create arcset: %+v err=%v", env, err)
	}

	code, env := doJSON(t, mux, http.MethodPost,
		"/api/arcsets/"+itoa(arc.ID)+"/append",
		map[string]any{"dataset_uid": ds.UID})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("append: code=%d body=%+v", code, env)
	}
	if ds.ShardCount == 0 {
		t.Fatal("dataset shard_count is zero")
	}
	for seq := 0; seq < ds.ShardCount; seq++ {
		code, env := doJSON(t, mux, http.MethodPost,
			"/api/arcsets/"+itoa(arc.ID)+"/import-data-shard",
			map[string]any{"dataset_uid": ds.UID, "dataset_seq": seq})
		if code != http.StatusOK || !env.OK {
			t.Fatalf("import-data-shard seq=%d: code=%d body=%+v", seq, code, env)
		}
	}
	code, env = doJSON(t, mux, http.MethodPost,
		"/api/arcsets/"+itoa(arc.ID)+"/import-data-shard",
		map[string]any{"dataset_uid": ds.UID})
	if code != http.StatusBadRequest || env.OK {
		t.Fatalf("missing dataset_seq: code=%d body=%+v", code, env)
	}

	// Data plane: PAD then EC; metadata plane: API import-parity.
	padRes, err := ecbuild.Pad(context.Background(), pool, ecbuild.Options{ArcsetID: arc.ID, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatalf("pad: %v", err)
	}
	padDir := filepath.Join(tmp, "padmeta")
	if err := shardmeta.WriteArcset(padDir, padRes.Shards, padRes.Replicas); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/import-parity",
		map[string]any{"metadata_dir": padDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("import pad: code=%d body=%+v", code, env)
	}
	ecRes, err := ecbuild.EC(context.Background(), pool, ecbuild.Options{ArcsetID: arc.ID, Group: 0, Stripe: 0})
	if err != nil {
		t.Fatalf("ec: %v", err)
	}
	ecDir := filepath.Join(tmp, "ecmeta")
	if err := shardmeta.WriteArcset(ecDir, ecRes.Shards, ecRes.Replicas); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/import-parity",
		map[string]any{"metadata_dir": ecDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("import ec: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/validate",
		map[string]any{"group": 0, "stripe_seq": 0})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("validate: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID), nil)
	var afterValidate struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(env.Data, &afterValidate); err != nil {
		t.Fatal(err)
	}
	if afterValidate.Status != "building" {
		t.Fatalf("validate must not change status, got %q", afterValidate.Status)
	}
	// Export requires completed; stripe validation alone must not set it.
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/complete", map[string]any{})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("complete: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/export", map[string]any{})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("export: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID)+"/datasets", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("arcset datasets: code=%d body=%+v", code, env)
	}
	var relations []map[string]any
	if err := json.Unmarshal(env.Data, &relations); err != nil || len(relations) != 1 {
		t.Fatalf("arcset datasets: %+v err=%v", relations, err)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID)+"/shards", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("arcset shards: code=%d body=%+v", code, env)
	}
	var arcShards []struct {
		ID         int64   `json:"id"`
		Type       string  `json:"type"`
		Partition  *int    `json:"partition"`
		StripeSeq  *int    `json:"stripe_seq"`
		Pos        *int    `json:"pos"`
		FilePath   string  `json:"file_path"`
		FileSize   int64   `json:"file_size"`
		LastCheck  any     `json:"last_check"`
		DatasetKey *string `json:"dataset_key"`
	}
	if err := json.Unmarshal(env.Data, &arcShards); err != nil {
		t.Fatal(err)
	}
	var dataShardID int64
	for _, sh := range arcShards {
		if sh.Type == "DATA" {
			dataShardID = sh.ID
			break
		}
	}
	if dataShardID == 0 {
		t.Fatalf("no DATA shard in %+v", arcShards)
	}

	code, env = doJSON(t, mux, http.MethodGet,
		"/api/arcsets/"+itoa(arc.ID)+"/shards?type=DATA&limit=1&offset=0", nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("paged arcset shards: code=%d body=%+v", code, env)
	}
	var arcShardPage struct {
		Items  []map[string]any `json:"items"`
		Total  int              `json:"total"`
		Limit  int              `json:"limit"`
		Offset int              `json:"offset"`
	}
	if err := json.Unmarshal(env.Data, &arcShardPage); err != nil {
		t.Fatal(err)
	}
	if len(arcShardPage.Items) != 1 || arcShardPage.Total != 2 ||
		arcShardPage.Items[0]["type"] != "DATA" {
		t.Fatalf("unexpected arcset shard page: %+v", arcShardPage)
	}

	code, env = doJSON(t, mux, http.MethodGet,
		"/api/arcsets/"+itoa(arc.ID)+"/shards?type=BOGUS", nil)
	if code != http.StatusBadRequest || env.OK || env.Code != errorCodeBadRequest {
		t.Fatalf("invalid shard type: code=%d body=%+v", code, env)
	}

	code, env = doJSON(t, mux, http.MethodGet, "/api/arcsets/"+itoa(arc.ID)+"/shards/"+itoa(dataShardID), nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("arcset shard detail: code=%d body=%+v", code, env)
	}
	var arcShardDetail struct {
		ID         int64   `json:"id"`
		Type       string  `json:"type"`
		DatasetKey *string `json:"dataset_key"`
		Seq        *int    `json:"seq"`
		GroupNo    *int    `json:"group_no"`
		Partition  *int    `json:"partition"`
		StripeSeq  *int    `json:"stripe_seq"`
		Pos        *int    `json:"pos"`
		FilePath   string  `json:"file_path"`
		FileSize   int64   `json:"file_size"`
		Checksum   *string `json:"checksum"`
		Replicas   []struct {
			ID       int64  `json:"id"`
			Kind     string `json:"kind"`
			Root     string `json:"root"`
			RelPath  string `json:"rel_path"`
			State    string `json:"state"`
			Priority int    `json:"priority"`
		} `json:"replicas"`
	}
	if err := json.Unmarshal(env.Data, &arcShardDetail); err != nil {
		t.Fatal(err)
	}
	if arcShardDetail.ID != dataShardID || len(arcShardDetail.Replicas) != 0 {
		t.Fatalf("completed arcset shard should have no replica records: %+v", arcShardDetail)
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

	if arcShardDetail.Seq == nil || arcShardDetail.GroupNo == nil ||
		arcShardDetail.Partition == nil || arcShardDetail.StripeSeq == nil || arcShardDetail.Pos == nil {
		t.Fatalf("DATA shard placement is incomplete: %+v", arcShardDetail)
	}
	recoveredDir := filepath.Join(tmp, "recovered-meta")
	if err := shardmeta.WriteArcsetData(recoveredDir, shardmeta.ShardRecord{
		DatasetUID:   ds.UID,
		DatasetKey:   stringValue(arcShardDetail.DatasetKey),
		DatasetSeq:   *arcShardDetail.Seq,
		GroupNo:      *arcShardDetail.GroupNo,
		StripeSeq:    *arcShardDetail.StripeSeq,
		Partition:    *arcShardDetail.Partition,
		Pos:          *arcShardDetail.Pos,
		Type:         "DATA",
		LogicalPath:  arcShardDetail.FilePath,
		FileSize:     arcShardDetail.FileSize,
		Checksum:     stringValue(arcShardDetail.Checksum),
		PaddedSize:   arcShardDetail.FileSize,
		OriginalSize: arcShardDetail.FileSize,
	}, nil); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/import-recovered",
		map[string]any{"metadata_dir": recoveredDir})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("import recovered: code=%d body=%+v", code, env)
	}
	extraRoot := filepath.Join(tmp, "arc-extra-object")
	replicaMeta := filepath.Join(tmp, "arc-replica-meta")
	if err := shardmeta.WriteArcsetReplicas(replicaMeta, []shardmeta.ReplicaRecord{{
		ArcsetID:  arc.ID,
		Partition: *arcShardDetail.Partition,
		StripeSeq: *arcShardDetail.StripeSeq,
		Pos:       *arcShardDetail.Pos,
		Kind:      "object",
		Root:      extraRoot,
		RelPath:   arcShardDetail.FilePath,
		State:     "online",
		Priority:  5,
	}}); err != nil {
		t.Fatal(err)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/add-replica",
		map[string]any{"metadata_dir": replicaMeta})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("add arcset replica: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodGet,
		"/api/arcsets/"+itoa(arc.ID)+"/shards/"+itoa(dataShardID), nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("arcset shard detail: code=%d body=%+v", code, env)
	}
	var withReplica struct {
		Replicas []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
		} `json:"replicas"`
	}
	if err := json.Unmarshal(env.Data, &withReplica); err != nil {
		t.Fatal(err)
	}
	if len(withReplica.Replicas) != 1 || withReplica.Replicas[0].Kind != "object" {
		t.Fatalf("unexpected arcset replicas: %+v", withReplica.Replicas)
	}
	code, env = doJSON(t, mux, http.MethodDelete,
		"/api/arcsets/"+itoa(arc.ID)+"/shards/"+itoa(dataShardID)+"/replicas/"+
			itoa(withReplica.Replicas[0].ID), nil)
	if code != http.StatusOK || !env.OK {
		t.Fatalf("delete arcset replica: code=%d body=%+v", code, env)
	}
	code, env = doJSON(t, mux, http.MethodPost, "/api/arcsets/"+itoa(arc.ID)+"/add-replica",
		map[string]any{"metadata_dir": replicaMeta})
	if code != http.StatusOK || !env.OK {
		t.Fatalf("re-add arcset replica: code=%d body=%+v", code, env)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}
