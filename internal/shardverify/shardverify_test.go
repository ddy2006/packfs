package shardverify

import (
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/location"
)

func writeFile(t *testing.T, dir, name string, data []byte) (string, string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path, fmt.Sprintf("%x", checksum.Sum256(data))
}

func TestCheckDATAFallsBackToNextReplica(t *testing.T) {
	dir := t.TempDir()
	bad, _ := writeFile(t, dir, "bad", []byte("evil"))
	good, sum := writeFile(t, dir, "good", []byte("good"))
	sh := location.ShardPath{
		Type: "DATA", FileSize: 4, Checksum: sum,
		Replicas: []location.ReplicaPath{
			{Kind: "global", State: "online", Priority: 0, Path: bad},
			{Kind: "node", NodeIP: "127.0.0.1", State: "online", Priority: 1, Path: good},
		},
	}
	res := Check(sh, true)
	if !res.OK || res.Status != StatusOK {
		t.Fatalf("expected shard to pass via fallback: %+v", res)
	}
	if res.Replicas[0].Status != StatusChecksumMismatch {
		t.Fatalf("first replica status=%s, want checksum_mismatch", res.Replicas[0].Status)
	}
	if res.Replicas[1].Status != StatusOK {
		t.Fatalf("second replica status=%s, want ok", res.Replicas[1].Status)
	}
}

func TestCheckPADRequiresZeroSize(t *testing.T) {
	dir := t.TempDir()
	empty, _ := writeFile(t, dir, "empty", nil)
	nonEmpty, _ := writeFile(t, dir, "nonempty", []byte("x"))
	for _, tc := range []struct {
		path   string
		wantOK bool
	}{
		{empty, true},
		{nonEmpty, false},
	} {
		sh := location.ShardPath{Type: "PAD", Replicas: []location.ReplicaPath{
			{Kind: "global", State: "online", Path: tc.path},
		}}
		res := Check(sh, false)
		if res.OK != tc.wantOK {
			t.Fatalf("PAD %s ok=%v, want %v: %+v", tc.path, res.OK, tc.wantOK, res)
		}
	}
}

func TestCheckECChecksum(t *testing.T) {
	dir := t.TempDir()
	path, sum := writeFile(t, dir, "ec", []byte("parity"))
	sh := location.ShardPath{
		Type: "EC", FileSize: 6, Checksum: sum,
		Replicas: []location.ReplicaPath{{Kind: "global", State: "online", Path: path}},
	}
	if res := Check(sh, true); !res.OK {
		t.Fatalf("valid EC should pass: %+v", res)
	}
	sh.Checksum = "deadbeef"
	if res := Check(sh, true); res.OK {
		t.Fatalf("bad EC checksum should fail: %+v", res)
	}
}

func TestCheckNeedStageAndStaging(t *testing.T) {
	dir := t.TempDir()
	path, sum := writeFile(t, dir, "data", []byte("data"))
	sh := location.ShardPath{
		Type: "DATA", FileSize: 4, Checksum: sum,
		Replicas: []location.ReplicaPath{
			{Kind: "offline", State: "online", Path: path, Reason: "NEED_STAGE: offline replica is managed downstream"},
			{Kind: "global", State: "staging", Path: path},
		},
	}
	res := Check(sh, true)
	if res.OK || res.Status != StatusNeedStage {
		t.Fatalf("expected need_stage: %+v", res)
	}
	if res.Replicas[0].Status != StatusNeedStage || res.Replicas[1].Status != StatusSkipped {
		t.Fatalf("unexpected replica statuses: %+v", res.Replicas)
	}
}
