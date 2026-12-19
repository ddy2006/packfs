package arcsetops

import (
	"path/filepath"
	"strings"

	"github.com/ddy2006/packfs/internal/arcset"
)

func supportedReplicaKind(kind string) bool {
	return kind == "global" || kind == "node" || kind == "object"
}

// isCanonicalArcsetReplica reports whether a replica record only repeats the
// canonical arcset layout location and therefore need not be stored in PG.
func isCanonicalArcsetReplica(a *arcset.Arcset, row *arcset.ShardRow,
	kind, root, rel string) bool {
	if a == nil || row == nil || (kind != "global" && kind != "object") {
		return false
	}
	if rel != "" && rel != row.FilePath {
		return false
	}
	var canonicalRoot string
	if kind == "global" {
		canonicalRoot = metaString(a.Metadata, "default_root")
		if canonicalRoot == "" {
			canonicalRoot = a.CurrentPath
		}
	} else {
		canonicalRoot = metaString(a.Metadata, "object_root")
		if canonicalRoot == "" {
			canonicalRoot = metaString(a.Metadata, "shard_object_root")
		}
	}
	if canonicalRoot == "" {
		return root == ""
	}
	if root == "" {
		return true
	}
	return sameLocationRoot(root, canonicalRoot)
}

func sameLocationRoot(a, b string) bool {
	if a == b {
		return true
	}
	if strings.Contains(a, "://") || strings.Contains(b, "://") {
		return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
	}
	aa, errA := filepath.Abs(a)
	bb, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return filepath.Clean(aa) == filepath.Clean(bb)
}
