// Package pipeline implements the small, serial WebUI workflow.
//
// Metadata steps call internal services directly. Data-plane steps invoke the
// packfs CLI with explicit argv; no shell is involved.
package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ddy2006/packfs/cmd/webui/job"
	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/arcsetops"
	"github.com/ddy2006/packfs/internal/builddata"
	"github.com/ddy2006/packfs/internal/dataset"
	"github.com/ddy2006/packfs/internal/datasetops"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/validate"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Options configures a Runner.
type Options struct {
	DBDir     string
	JobDir    string
	PackfsBin string
	Pool      *pgxpool.Pool
}

// Runner executes one job at a time. It has no mutable per-job state.
type Runner struct {
	dbDir     string
	jobDir    string
	packfsBin string
	pool      *pgxpool.Pool
}

// New creates a Runner and applies the same defaults as the WebUI process.
func New(opts Options) *Runner {
	dbDir := opts.DBDir
	if dbDir == "" {
		dbDir = dataset.DefaultDBDir()
	}
	jobDir := opts.JobDir
	if jobDir == "" {
		jobDir = DefaultJobDir(dbDir)
	}
	if abs, err := filepath.Abs(jobDir); err == nil {
		jobDir = abs
	}
	bin := opts.PackfsBin
	if bin == "" {
		bin = os.Getenv("PACKFS_BIN")
	}
	if bin == "" {
		bin = "packfs"
	}
	return &Runner{dbDir: dbDir, jobDir: jobDir, packfsBin: bin, pool: opts.Pool}
}

// DefaultJobDir returns the job work root used when --job-dir is not set.
func DefaultJobDir(dbDir string) string {
	if v := os.Getenv("PACKFS_WEBUI_JOB_DIR"); v != "" {
		return v
	}
	if v := os.Getenv("PACKFS_STORE_ROOT"); v != "" {
		return filepath.Join(v, "jobs")
	}
	if dbDir != "" {
		return filepath.Join(filepath.Dir(dbDir), "jobs")
	}
	return filepath.Join(os.TempDir(), "packfs-webui-jobs")
}

// Run executes one workflow. The job's params are produced by the job API.
func (r *Runner) Run(ctx context.Context, j *job.Job) error {
	spec, err := specFromParams(j.Params())
	if err != nil {
		j.Log("ERROR: " + err.Error())
		return err
	}
	if spec.Type == "full_pipeline" && spec.Arcset == nil {
		err := fmt.Errorf("full_pipeline requires arcset")
		j.Log("ERROR: " + err.Error())
		return err
	}
	if spec.Type == "full_pipeline" && r.pool == nil {
		err := fmt.Errorf("PostgreSQL is required for full_pipeline")
		j.Log("ERROR: " + err.Error())
		return err
	}

	workDir := filepath.Join(r.jobDir, j.ID())
	metaDir := filepath.Join(workDir, "meta")
	if err := os.MkdirAll(metaDir, 0755); err != nil {
		j.Log("ERROR: " + err.Error())
		return err
	}

	var (
		datasetUID string
		sqlitePath string
		shardCount int
		arcsetID   int64
		datasetKey string
	)

	if err := beginStep(j, "dataset.create"); err != nil {
		return err
	}
	created, err := datasetops.Create(ctx, datasetops.CreateOptions{
		RootDir:        spec.RootDir,
		Name:           spec.Name,
		DBDir:          r.dbDir,
		TargetRoot:     spec.ShardRoot,
		PlanFile:       spec.PlanFile,
		Format:         spec.Format,
		Compress:       spec.Compress,
		ShardMaxBytes:  spec.ShardMaxBytes,
		ShardSortRegex: spec.ShardSortRegex,
		ShardSortIndex: spec.ShardSortIndex,
		GroupRegex:     spec.GroupRegex,
		GroupIndex:     spec.GroupIndex,
		GroupSize:      spec.GroupSize,
	})
	if err != nil {
		return stepError(j, err)
	}
	datasetUID = created.Dataset.UID
	sqlitePath = created.SQLitePath
	shardCount = created.ShardCount
	endStep(j, map[string]any{
		"dataset_uid": datasetUID,
		"sqlite_path": sqlitePath,
		"shard_count": shardCount,
	})

	if err := beginStep(j, "dataset.pack"); err != nil {
		return err
	}
	for seq := 0; seq < shardCount; seq++ {
		dir := filepath.Join(metaDir, fmt.Sprintf("%04d", seq))
		if err := os.MkdirAll(dir, 0755); err != nil {
			return stepError(j, err)
		}
		if _, err := r.runCLI(ctx, j,
			"shard", "pack",
			"--dataset-db", sqlitePath,
			"--dataset-seq", strconv.Itoa(seq),
			"--metadata-out", dir,
		); err != nil {
			return stepError(j, err)
		}
		j.Log(fmt.Sprintf("packed dataset_seq=%d", seq))
	}
	endStep(j, map[string]any{"packed": shardCount})

	if err := beginStep(j, "dataset.import"); err != nil {
		return err
	}
	imported, replicas := 0, 0
	for seq := 0; seq < shardCount; seq++ {
		dir := filepath.Join(metaDir, fmt.Sprintf("%04d", seq))
		res, err := datasetops.ImportShard(ctx, sqlitePath, dir)
		if err != nil {
			return stepError(j, err)
		}
		imported += res.Shards
		replicas += res.Replicas
	}
	endStep(j, map[string]any{"imported": imported, "replicas": replicas})

	if err := beginStep(j, "dataset.mark_built"); err != nil {
		return err
	}
	if _, count, err := datasetops.MarkBuilt(ctx, sqlitePath); err != nil {
		return stepError(j, err)
	} else {
		endStep(j, map[string]any{"shard_count": count})
	}

	if err := beginStep(j, "dataset.verify"); err != nil {
		return err
	}
	args := []string{"shard", "verify", "--dataset-db", sqlitePath, "--json"}
	if spec.VerifyChecksum {
		args = append(args, "--checksum")
	}
	out, verifyErr := r.runCLI(ctx, j, args...)
	var report struct {
		OK     bool              `json:"ok"`
		Shards int               `json:"shards"`
		Issues []json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(out, &report); err != nil {
		if verifyErr != nil {
			return stepError(j, verifyErr)
		}
		return stepError(j, fmt.Errorf("parse shard verify output: %w", err))
	}
	if !report.OK {
		return stepError(j, fmt.Errorf("shard verification failed: %d issue(s)", len(report.Issues)))
	}
	if verifyErr != nil {
		return stepError(j, verifyErr)
	}
	endStep(j, map[string]any{"shards": report.Shards, "issues": len(report.Issues)})

	if spec.Type == "full_pipeline" {
		if err := beginStep(j, "arcset.create"); err != nil {
			return err
		}
		createdArcset, err := arcsetops.Create(ctx, r.pool, arcsetops.CreateOptions{
			Name:              spec.Arcset.Name,
			TargetRoot:        spec.Arcset.TargetRoot,
			EC:                spec.Arcset.EC,
			Groups:            spec.Arcset.Groups,
			Layout:            spec.Arcset.Layout,
			PartitionWidth:    spec.Arcset.PartitionWidth,
			SeqWidth:          spec.Arcset.SeqWidth,
			PartitionCapacity: spec.Arcset.PartitionCapacityBytes,
			ShardMaxBytes:     spec.Arcset.ShardMaxBytes,
		})
		if err != nil {
			return stepError(j, err)
		}
		arcsetID = int64(createdArcset.Arcset.ID)
		endStep(j, map[string]any{
			"arcset_id":       arcsetID,
			"partition_count": createdArcset.PartitionCount,
		})

		if err := beginStep(j, "arcset.append"); err != nil {
			return err
		}
		appended, err := arcsetops.Append(ctx, r.pool, arcsetops.AppendOptions{
			ArcsetID:  arcsetID,
			DatasetDB: sqlitePath,
		})
		if err != nil {
			return stepError(j, err)
		}
		datasetKey = appended.DatasetKey
		endStep(j, map[string]any{
			"dataset_key":  datasetKey,
			"append_order": appended.Relation.AppendOrder,
		})

		if err := beginStep(j, "arcset.import_data"); err != nil {
			return err
		}
		n, err := builddata.BuildData(ctx, r.pool, builddata.Options{
			ArcsetID: arcsetID, DatasetUID: datasetUID,
		})
		if err != nil {
			return stepError(j, err)
		}
		endStep(j, map[string]any{"imported": n})

		if spec.Arcset.M > 0 {
			if err := r.padAndEC(ctx, j, arcsetID, metaDir); err != nil {
				return err
			}
		}

		if err := beginStep(j, "stripe.validate"); err != nil {
			return err
		}
		summary, err := validate.RunArcset(ctx, r.pool, arcsetID)
		if err != nil {
			return stepError(j, err)
		}
		if summary.FailedShards > 0 {
			return stepError(j, fmt.Errorf("%d DATA shard(s) failed in %d stripe(s)",
				summary.FailedShards, summary.FailedStripes))
		}
		endStep(j, map[string]any{
			"stripes": summary.Stripes, "failed_shards": summary.FailedShards,
		})

		if err := beginStep(j, "arcset.complete"); err != nil {
			return err
		}
		complete, err := arcsetops.Complete(ctx, r.pool, arcsetID)
		if err != nil {
			return stepError(j, err)
		}
		endStep(j, map[string]any{
			"status": complete.Status, "shards": complete.Shards, "stripes": complete.Stripes,
		})

		if spec.Export {
			if err := beginStep(j, "arcset.export"); err != nil {
				return err
			}
			out, err := r.runCLI(ctx, j,
				"arcset", "export",
				"--id", strconv.FormatInt(arcsetID, 10),
				"--target-root", spec.Arcset.TargetRoot,
			)
			if err != nil {
				return stepError(j, err)
			}
			var exported struct {
				Manifest string `json:"manifest"`
			}
			_ = json.Unmarshal(out, &exported)
			endStep(j, map[string]any{"manifest": exported.Manifest})
		}
	}

	resultStatus := "built"
	if arcsetID > 0 {
		resultStatus = "completed"
	}
	result := map[string]any{
		"dataset_uid": datasetUID,
		"sqlite_path": sqlitePath,
		"shard_count": shardCount,
		"status":      resultStatus,
	}
	if arcsetID > 0 {
		result["arcset_id"] = arcsetID
		result["dataset_key"] = datasetKey
	}
	j.Complete(result)
	return nil
}

func (r *Runner) padAndEC(ctx context.Context, j *job.Job, arcsetID int64, metaDir string) error {
	stripes, err := arcset.NewPGStore(r.pool).ListStripes(ctx, arcsetID, nil)
	if err != nil {
		return stepError(j, err)
	}

	if err := beginStep(j, "stripe.pad"); err != nil {
		return err
	}
	padDir := filepath.Join(metaDir, "pad")
	pads := 0
	for _, st := range stripes {
		dir := filepath.Join(padDir, fmt.Sprintf("%d-%d", st.GroupNo, st.StripeSeq))
		if err := os.MkdirAll(dir, 0755); err != nil {
			return stepError(j, err)
		}
		out, err := r.runCLI(ctx, j,
			"stripe", "pad",
			"--arcset-id", strconv.FormatInt(arcsetID, 10),
			"--group", strconv.Itoa(st.GroupNo),
			"--stripe-seq", strconv.Itoa(st.StripeSeq),
			"--metadata-out", dir,
		)
		if err != nil {
			return stepError(j, err)
		}
		var res struct {
			Pads int `json:"pads"`
		}
		_ = json.Unmarshal(out, &res)
		pads += res.Pads
	}
	endStep(j, map[string]any{"stripes": len(stripes), "pads": pads})

	if err := beginStep(j, "arcset.import_pad"); err != nil {
		return err
	}
	imported := 0
	for _, st := range stripes {
		dir := filepath.Join(padDir, fmt.Sprintf("%d-%d", st.GroupNo, st.StripeSeq))
		n, err := arcsetops.ImportParity(ctx, r.pool, arcsetID, dir)
		if err != nil {
			return stepError(j, err)
		}
		imported += n
	}
	endStep(j, map[string]any{"imported": imported})

	if err := beginStep(j, "stripe.ec"); err != nil {
		return err
	}
	ecDir := filepath.Join(metaDir, "ec")
	shards := 0
	for _, st := range stripes {
		dir := filepath.Join(ecDir, fmt.Sprintf("%d-%d", st.GroupNo, st.StripeSeq))
		if err := os.MkdirAll(dir, 0755); err != nil {
			return stepError(j, err)
		}
		out, err := r.runCLI(ctx, j,
			"stripe", "ec",
			"--arcset-id", strconv.FormatInt(arcsetID, 10),
			"--group", strconv.Itoa(st.GroupNo),
			"--stripe-seq", strconv.Itoa(st.StripeSeq),
			"--metadata-out", dir,
		)
		if err != nil {
			return stepError(j, err)
		}
		var res struct {
			Shards int `json:"shards"`
		}
		_ = json.Unmarshal(out, &res)
		shards += res.Shards
	}
	endStep(j, map[string]any{"stripes": len(stripes), "shards": shards})

	if err := beginStep(j, "arcset.import_ec"); err != nil {
		return err
	}
	imported = 0
	for _, st := range stripes {
		dir := filepath.Join(ecDir, fmt.Sprintf("%d-%d", st.GroupNo, st.StripeSeq))
		n, err := arcsetops.ImportParity(ctx, r.pool, arcsetID, dir)
		if err != nil {
			return stepError(j, err)
		}
		imported += n
	}
	endStep(j, map[string]any{"imported": imported})
	return nil
}

func (r *Runner) runCLI(ctx context.Context, j *job.Job, args ...string) ([]byte, error) {
	display := r.packfsBin + " " + strings.Join(args, " ")
	j.Log("$ " + display)
	cmd := exec.CommandContext(ctx, r.packfsBin, args...)
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	for _, line := range strings.Split(strings.TrimSpace(stderr.String()), "\n") {
		if line != "" {
			j.Log("  " + line)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line != "" {
			j.Log("  " + line)
		}
	}
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		return stdout.Bytes(), fmt.Errorf("%s: %w (%s)", display, err, msg)
	}
	return stdout.Bytes(), nil
}

func beginStep(j *job.Job, name string) error {
	if err := j.BeginStep(name); err != nil {
		return err
	}
	j.Log(">>> " + name)
	return nil
}

func endStep(j *job.Job, result map[string]any) {
	j.EndStep(result)
}

func stepError(j *job.Job, err error) error {
	j.Log("ERROR: " + err.Error())
	return err
}

// --- spec parsing ---

type Spec struct {
	Type           string
	RootDir        string
	Name           string
	ShardRoot      string
	PlanFile       string
	Format         string
	Compress       string
	ShardMaxBytes  int64
	ShardSortRegex string
	ShardSortIndex string
	GroupRegex     string
	GroupIndex     int
	GroupSize      int
	VerifyChecksum bool
	Export         bool
	Arcset         *ArcsetSpec
}

type ArcsetSpec struct {
	Name                   string
	TargetRoot             string
	EC                     string
	Groups                 int
	Layout                 string
	PartitionWidth         int
	SeqWidth               int
	PartitionCapacity      string
	PartitionCapacityBytes int64
	ShardMaxBytes          int64
	M                      int
}

func specFromParams(p map[string]any) (*Spec, error) {
	s := &Spec{
		Type:           paramString(p, "type"),
		RootDir:        paramString(p, "root_dir"),
		Name:           paramString(p, "name"),
		ShardRoot:      paramString(p, "shard_root"),
		PlanFile:       paramString(p, "plan_file"),
		Format:         paramString(p, "format"),
		Compress:       paramString(p, "compress"),
		ShardMaxBytes:  paramInt64(p, "shard_max_bytes"),
		ShardSortRegex: paramString(p, "shard_sort_regex"),
		ShardSortIndex: paramString(p, "shard_sort_index"),
		GroupRegex:     paramString(p, "group_regex"),
		GroupIndex:     paramInt(p, "group_index"),
		GroupSize:      paramInt(p, "group_size"),
		VerifyChecksum: true,
		Export:         paramBool(p, "export"),
	}
	if v, ok := p["verify_checksum"]; ok {
		s.VerifyChecksum = paramBoolValue(v)
	}
	if s.Type != "dataset_pipeline" && s.Type != "full_pipeline" {
		return nil, fmt.Errorf("invalid job type %q", s.Type)
	}
	if s.RootDir == "" {
		return nil, fmt.Errorf("root_dir is required")
	}
	if s.GroupRegex != "" && s.GroupIndex == 0 {
		s.GroupIndex = 1
	}
	if s.Format == "" {
		s.Format = "bin"
	}
	if s.Type == "full_pipeline" {
		am, ok := p["arcset"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("arcset is required")
		}
		a := &ArcsetSpec{
			Name:              paramString(am, "name"),
			TargetRoot:        paramString(am, "target_root"),
			EC:                paramString(am, "ec"),
			Groups:            paramInt(am, "groups"),
			Layout:            paramString(am, "layout"),
			PartitionWidth:    paramInt(am, "partition_width"),
			SeqWidth:          paramInt(am, "seq_width"),
			PartitionCapacity: paramString(am, "partition_capacity"),
			ShardMaxBytes:     paramInt64(am, "shard_max_bytes"),
		}
		if a.Name == "" || a.TargetRoot == "" || a.EC == "" {
			return nil, fmt.Errorf("arcset name, target_root and ec are required")
		}
		if a.Groups == 0 {
			a.Groups = 1
		}
		if a.Layout == "" {
			a.Layout = "raid3"
		}
		if a.PartitionWidth == 0 {
			a.PartitionWidth = 2
		}
		if a.SeqWidth == 0 {
			a.SeqWidth = 3
		}
		cfg, err := ec.ParseConfig(a.EC)
		if err != nil {
			return nil, err
		}
		if err := cfg.Validate(); err != nil {
			return nil, err
		}
		a.M = cfg.M
		capacity, err := arcsetops.ParseBytes(a.PartitionCapacity)
		if err != nil || capacity <= 0 {
			return nil, fmt.Errorf("invalid arcset partition_capacity")
		}
		a.PartitionCapacityBytes = capacity
		s.Arcset = a
	}
	return s, nil
}

func paramString(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func paramInt(m map[string]any, key string) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

func paramInt64(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case int:
		return int64(v)
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

func paramBool(m map[string]any, key string) bool {
	return paramBoolValue(m[key])
}

func paramBoolValue(v any) bool {
	b, _ := v.(bool)
	return b
}
