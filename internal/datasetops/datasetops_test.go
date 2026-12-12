package datasetops_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/shard"
	"github.com/ddy2006/packfs/internal/shardmeta"
)

func TestImportShardRejectsOversize(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir: src, Name: "oversize", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: filepath.Join(tmp, "shards"), Format: "bin", ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	metaDir := filepath.Join(tmp, "meta")
	if err := shardmeta.WriteDataset(metaDir, shardmeta.ShardRecord{
		DatasetUID: res.Dataset.UID, DatasetSeq: 0, Type: "DATA",
		LogicalPath: "0000.bin", FileSize: 11,
	}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = datasetops.ImportShard(context.Background(), res.SQLitePath, metaDir)
	if err == nil || !strings.Contains(err.Error(), "exceeds shard_max_bytes") {
		t.Fatalf("import oversize err=%v", err)
	}
}

func TestCreateBuildScanMarkBuilt(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	shardDir := filepath.Join(tmp, "shards")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.dat", "b.dat", "c.dat"} {
		if err := os.WriteFile(filepath.Join(src, name), []byte("0123456789"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "ops-ds",
		DBDir:         dbDir,
		TargetRoot:    shardDir,
		Format:        "bin",
		ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if result.Dataset.Status != "building" || result.ShardCount != 3 {
		t.Fatalf("plan result: status=%s shards=%d", result.Dataset.Status, result.ShardCount)
	}
	shards, err := datasetops.ListShards(context.Background(), result.SQLitePath, "planned")
	if err != nil || len(shards) != 3 {
		t.Fatalf("planned shards: len=%d err=%v", len(shards), err)
	}

	infos, err := datasetops.Scan(context.Background(), dbDir)
	if err != nil || len(infos) != 1 {
		t.Fatalf("scan: len=%d err=%v", len(infos), err)
	}
	if infos[0].Dataset.UID != result.Dataset.UID {
		t.Fatalf("scan uid=%s", infos[0].Dataset.UID)
	}
	info, err := datasetops.LoadInfoByUID(context.Background(), dbDir, result.Dataset.UID)
	if err != nil || info.Dataset.Name != "ops-ds" {
		t.Fatalf("load: %+v err=%v", info, err)
	}

	ds, count, err := datasetops.BuildShards(context.Background(), result.SQLitePath)
	if err != nil {
		t.Fatalf("build shards: %v", err)
	}
	if count != 3 || ds.Status != "built" {
		t.Fatalf("build result: count=%d status=%s", count, ds.Status)
	}
	files, err := os.ReadDir(shardDir)
	if err != nil || len(files) != 3 {
		t.Fatalf("shard files: %d err=%v", len(files), err)
	}

	ds, _, err = datasetops.MarkBuilt(context.Background(), result.SQLitePath)
	if err != nil || ds.Status != "built" {
		t.Fatalf("mark built idempotent: status=%s err=%v", ds.Status, err)
	}
}

func TestMarkBuiltClearsGlobalReplicaRoot(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	shardDir := filepath.Join(tmp, "shards")
	otherDir := filepath.Join(tmp, "other")
	for _, dir := range []string{src, shardDir, otherDir} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	res, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir: src, Name: "replica-root", DBDir: filepath.Join(tmp, "db"),
		TargetRoot: shardDir, Format: "bin", ShardMaxBytes: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := res.Dataset.Metadata["checksum_algo"].(string); got != "blake3" {
		t.Fatalf("checksum_algo=%q, want blake3", got)
	}
	shards, err := datasetops.ListShards(ctx, res.SQLitePath, "")
	if err != nil || len(shards) != 1 {
		t.Fatalf("list shards: len=%d err=%v", len(shards), err)
	}
	sh := shards[0]
	if err := os.WriteFile(filepath.Join(shardDir, sh.FilePath), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	metaDir := filepath.Join(tmp, "meta")
	if err := shardmeta.WriteDataset(metaDir, shardmeta.ShardRecord{
		DatasetUID: res.Dataset.UID, DatasetSeq: sh.Seq, Type: "DATA",
		LogicalPath: sh.FilePath, FileSize: 10,
	}, []shardmeta.ReplicaRecord{{
		DatasetUID: res.Dataset.UID, DatasetSeq: sh.Seq, Kind: "global",
		Root: shardDir, RelPath: sh.FilePath, State: "online",
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := datasetops.ImportShard(ctx, res.SQLitePath, metaDir); err != nil {
		t.Fatal(err)
	}

	dsDB, err := db.OpenDatasetSQLite(res.SQLitePath, false)
	if err != nil {
		t.Fatal(err)
	}
	store := shard.NewDatasetStore(dsDB)
	for _, replica := range []*shard.Replica{
		{ShardID: sh.ID, Kind: "global", Root: otherDir, RelPath: sh.FilePath, State: "online"},
		{ShardID: sh.ID, Kind: "node", NodeIP: "10.0.0.1", Root: shardDir, RelPath: sh.FilePath, State: "online"},
		{ShardID: sh.ID, Kind: "global", Root: "", RelPath: sh.FilePath, State: "online"},
	} {
		if err := store.UpsertReplica(ctx, replica); err != nil {
			dsDB.Close()
			t.Fatal(err)
		}
	}
	dsDB.Close()

	if _, _, err := datasetops.MarkBuilt(ctx, res.SQLitePath); err != nil {
		t.Fatalf("mark built: %v", err)
	}

	dsDB, err = db.OpenDatasetSQLite(res.SQLitePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dsDB.Close()
	replicas, err := shard.NewDatasetStore(dsDB).ListReplicas(ctx, sh.ID)
	if err != nil {
		t.Fatal(err)
	}
	var globalEmpty, globalOther, nodeRoot int
	for _, replica := range replicas {
		switch {
		case replica.Kind == "global" && replica.Root == "":
			globalEmpty++
		case replica.Kind == "global" && replica.Root == otherDir:
			globalOther++
		case replica.Kind == "node" && replica.Root == shardDir:
			nodeRoot++
		default:
			t.Fatalf("unexpected replica kind=%s root=%q", replica.Kind, replica.Root)
		}
	}
	if globalEmpty != 1 || globalOther != 1 || nodeRoot != 1 {
		t.Fatalf("global_empty=%d global_other=%d node_shard_root=%d replicas=%+v",
			globalEmpty, globalOther, nodeRoot, replicas)
	}
}

func TestCreateDefaultShardRootIsPerDataset(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbDir := filepath.Join(tmp, "db")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "per-dataset",
		DBDir:         dbDir,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	got, _ := result.Dataset.Metadata["shard_root"].(string)
	want := filepath.Join(dbDir, result.Dataset.UID, "shard")
	if got != want {
		t.Fatalf("default shard_root = %q, want %q", got, want)
	}
}

func TestCreateStoreRootLayout(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	storeRoot := filepath.Join(tmp, "store")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "store-layout",
		StoreRoot:     storeRoot,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	key := dataset.DiscoveredDatasetKey(result.Dataset.UID)
	wantRoot := filepath.Join(storeRoot, "datasets", key)
	wantDB := filepath.Join(wantRoot, "dataset.db")
	if result.SQLitePath != wantDB {
		t.Fatalf("sqlite_path = %q, want %q", result.SQLitePath, wantDB)
	}
	meta := result.Dataset.Metadata
	if got := meta["dataset_key"]; got != key {
		t.Fatalf("dataset_key = %v, want %s", got, key)
	}
	if got := meta["default_root"]; got != wantRoot {
		t.Fatalf("default_root = %v, want %s", got, wantRoot)
	}
	if got := meta["shard_root"]; got != filepath.Join(wantRoot, "shard") {
		t.Fatalf("shard_root = %v", got)
	}
}

func TestScanStoreRootLayout(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	storeRoot := filepath.Join(tmp, "store")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "store-scan",
		StoreRoot:     storeRoot,
		Format:        "bin",
		ShardMaxBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	datasetsDir := filepath.Join(storeRoot, "datasets")
	infos, err := datasetops.Scan(context.Background(), datasetsDir)
	if err != nil || len(infos) != 1 {
		t.Fatalf("scan: len=%d err=%v", len(infos), err)
	}
	if infos[0].SQLitePath != result.SQLitePath {
		t.Fatalf("scan path=%q, want %q", infos[0].SQLitePath, result.SQLitePath)
	}
	info, err := datasetops.LoadInfoByUID(context.Background(), datasetsDir, result.Dataset.UID)
	if err != nil || info.SQLitePath != result.SQLitePath {
		t.Fatalf("load by uid: %+v err=%v", info, err)
	}
	key, _ := result.Dataset.Metadata["dataset_key"].(string)
	infos, err = datasetops.Scan(context.Background(), filepath.Join(datasetsDir, key))
	if err != nil || len(infos) != 1 {
		t.Fatalf("scan dataset dir: len=%d err=%v", len(infos), err)
	}
}

func TestCreateWithPlanFile(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbPath := filepath.Join(tmp, "dataset.db")
	planPath := filepath.Join(tmp, "plan.tsv")
	if err := os.MkdirAll(filepath.Join(src, "1177938016"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"1177938016_1177940019_ch133.dat",
		"1177938016_1177940020_ch133.dat",
	} {
		if err := os.WriteFile(filepath.Join(src, "1177938016", name), []byte("0123456789"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	plan := `# packfs-plan v1
shard_name	file_path	offset	size
1177940019_1177940020_ch133.tar.zst	1177938016/1177938016_1177940019_ch133.dat	0	0
1177940019_1177940020_ch133.tar.zst	1177938016/1177938016_1177940020_ch133.dat	0	0
`
	if err := os.WriteFile(planPath, []byte(plan), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		Name:          "1177938016",
		DatasetDB:     dbPath,
		Format:        "tar",
		Compress:      "zstd",
		ShardMaxBytes: 1 << 20,
		PlanFile:      planPath,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if result.ShardCount != 1 {
		t.Fatalf("shard count = %d", result.ShardCount)
	}
	shards, err := datasetops.ListShards(context.Background(), result.SQLitePath, "planned")
	if err != nil || len(shards) != 1 {
		t.Fatalf("shards: %d err=%v", len(shards), err)
	}
	if shards[0].FilePath != "1177940019_1177940020_ch133.tar.zst" {
		t.Fatalf("logical path = %q", shards[0].FilePath)
	}
}

func TestCreateWithInvalidPlanLeavesNoDataset(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src")
	dbPath := filepath.Join(tmp, "dataset.db")
	planPath := filepath.Join(tmp, "plan.tsv")
	if err := os.MkdirAll(src, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.dat"), []byte("0123456789"), 0644); err != nil {
		t.Fatal(err)
	}
	plan := `# packfs-plan v1
shard_name	file_path	offset	size
x.tar	missing.dat	0	0
`
	if err := os.WriteFile(planPath, []byte(plan), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := datasetops.Create(context.Background(), datasetops.CreateOptions{
		RootDir:       src,
		DatasetDB:     dbPath,
		Format:        "tar",
		ShardMaxBytes: 1 << 20,
		PlanFile:      planPath,
	}); err == nil {
		t.Fatal("expected invalid plan error")
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("dataset DB should not exist, stat err=%v", err)
	}
}

func TestValidateUID(t *testing.T) {
	if err := dataset.ValidateUID("11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{"", "../x", "a/b", ".", ".."} {
		if err := dataset.ValidateUID(uid); err == nil {
			t.Fatalf("ValidateUID(%q) expected error", uid)
		}
	}
}
