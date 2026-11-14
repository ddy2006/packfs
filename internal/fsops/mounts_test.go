package fsops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParsePackfsMountInfo(t *testing.T) {
	data := []byte(`36 25 0:32 / /mnt/pk rw,nosuid,nodev - fuse.packfs packfs:dataset:11111111-1111-4111-8111-111111111111 rw
37 25 0:33 / /mnt/arc rw,nosuid,nodev - fuse.packfs packfs:arcset:7 rw
38 25 0:34 / /mnt/other rw,nosuid,nodev - ext4 /dev/sda1 rw
`)
	mounts := parseMountInfo(data)
	if len(mounts) != 2 {
		t.Fatalf("mounts=%d, want 2: %+v", len(mounts), mounts)
	}
	if mounts[0].Type != "dataset" || mounts[0].Target != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("dataset mount: %+v", mounts[0])
	}
	if mounts[1].Type != "arcset" || mounts[1].Target != "7" {
		t.Fatalf("arcset mount: %+v", mounts[1])
	}
}

func TestParsePackfsMountOutput(t *testing.T) {
	data := []byte(`packfs:dataset:11111111-1111-4111-8111-111111111111 on /mnt/pk (macfuse, nodev, nosuid)
packfs:arcset:7 on /mnt/arc (macfuse, nodev, nosuid)
/dev/sda1 on /mnt/other (ext4, rw)
`)
	mounts := parseMountOutput(data)
	if len(mounts) != 2 {
		t.Fatalf("mounts=%d, want 2: %+v", len(mounts), mounts)
	}
	if mounts[0].MountPoint != "/mnt/pk" || mounts[0].Type != "dataset" {
		t.Fatalf("dataset mount: %+v", mounts[0])
	}
	if mounts[1].MountPoint != "/mnt/arc" || mounts[1].Target != "7" {
		t.Fatalf("arcset mount: %+v", mounts[1])
	}
}

func TestResolveDatasetDB(t *testing.T) {
	dir := t.TempDir()
	uid := "11111111-1111-4111-8111-111111111111"
	path := filepath.Join(dir, uid+".db")
	if err := os.WriteFile(path, []byte("db"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := ResolveDatasetDB(dir, "", "")
	if err != nil || got != path {
		t.Fatalf("single db: got=%q err=%v", got, err)
	}
	got, err = ResolveDatasetDB(dir, "", uid)
	if err != nil || got != path {
		t.Fatalf("uid db: got=%q err=%v", got, err)
	}

	other := filepath.Join(dir, "22222222-2222-4222-8222-222222222222.db")
	if err := os.WriteFile(other, []byte("db"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveDatasetDB(dir, "", ""); err == nil {
		t.Fatal("expected ambiguity error with multiple dbs")
	}
}
