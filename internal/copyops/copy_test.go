package copyops_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ddy2006/packfs/internal/checksum"
	"github.com/ddy2006/packfs/internal/copyops"
	"github.com/ddy2006/packfs/internal/location"
)

func TestCopyIOModes(t *testing.T) {
	for _, mode := range []string{"stream", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			tmp := t.TempDir()
			srcRoot := filepath.Join(tmp, "src")
			dstRoot := filepath.Join(tmp, "dst")
			if err := os.MkdirAll(srcRoot, 0755); err != nil {
				t.Fatal(err)
			}
			data := []byte("copy me through a chunked path")
			if err := os.WriteFile(filepath.Join(srcRoot, "x.bin"), data, 0644); err != nil {
				t.Fatal(err)
			}
			sum := fmt.Sprintf("%x", checksum.Sum256(data))
			shards := []location.ShardPath{{
				LogicalPath: "x.bin",
				Checksum:    sum,
				Replicas: []location.ReplicaPath{{
					Kind: "global", Root: srcRoot, RelPath: "x.bin",
					Path: filepath.Join(srcRoot, "x.bin"), Available: true,
				}},
			}}
			results, err := copyops.Copy(context.Background(), copyops.Options{
				Shards: shards, ToKind: "global", ToRoot: dstRoot,
				IOMode: mode, ChunkSize: 1024,
			})
			if err != nil {
				t.Fatalf("copy: %v", err)
			}
			if len(results) != 1 || results[0].Checksum != sum {
				t.Fatalf("results=%+v", results)
			}
			got, err := os.ReadFile(filepath.Join(dstRoot, "x.bin"))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(data) {
				t.Fatalf("copied data=%q", got)
			}
		})
	}
}

func TestResultJSONUsesSnakeCase(t *testing.T) {
	data, err := json.Marshal(copyops.Result{
		DatasetSeq: 2, LogicalPath: "0/002", TargetPath: "/stage/0/002",
		TargetKind: "global", TargetRoot: "/stage", FileSize: 12, Checksum: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for _, want := range []string{
		`"dataset_seq":2`, `"logical_path":"0/002"`, `"target_path":"/stage/0/002"`,
		`"target_kind":"global"`, `"target_root":"/stage"`, `"file_size":12`, `"checksum":"abc"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("result JSON missing %s: %s", want, out)
		}
	}
}

func TestCopyChecksumMismatchDoesNotPublish(t *testing.T) {
	tmp := t.TempDir()
	srcRoot := filepath.Join(tmp, "src")
	dstRoot := filepath.Join(tmp, "dst")
	if err := os.MkdirAll(srcRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcRoot, "x.bin"), []byte("data"), 0644); err != nil {
		t.Fatal(err)
	}
	_, err := copyops.Copy(context.Background(), copyops.Options{
		Shards: []location.ShardPath{{
			LogicalPath: "x.bin", Checksum: "deadbeef",
			Replicas: []location.ReplicaPath{{
				Kind: "global", Root: srcRoot, RelPath: "x.bin",
				Path: filepath.Join(srcRoot, "x.bin"), Available: true,
			}},
		}},
		ToKind: "global", ToRoot: dstRoot, IOMode: "stream",
	})
	if err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if _, statErr := os.Stat(filepath.Join(dstRoot, "x.bin")); !os.IsNotExist(statErr) {
		t.Fatalf("target should not be published, err=%v", statErr)
	}
}
