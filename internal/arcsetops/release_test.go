package arcsetops

import (
	"path/filepath"
	"testing"
)

func TestPathWithinRoot(t *testing.T) {
	root := t.TempDir()
	if !pathWithinRoot(root, filepath.Join(root, "0", "shard.bin")) {
		t.Fatal("child path should be within root")
	}
	if pathWithinRoot(root, filepath.Join(root, "..", "escape.bin")) {
		t.Fatal("parent traversal should be rejected")
	}
	if pathWithinRoot(root, "/etc/passwd") {
		t.Fatal("absolute path outside root should be rejected")
	}
}
