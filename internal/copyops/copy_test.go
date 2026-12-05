package copyops_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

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
			sum := fmt.Sprintf("%x", sha256.Sum256(data))
			shards := []location.ShardPath{{
				LogicalPath: "x.bin",
				SHA256:      sum,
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
			if len(results) != 1 || results[0].SHA256 != sum {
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
			LogicalPath: "x.bin", SHA256: "deadbeef",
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
