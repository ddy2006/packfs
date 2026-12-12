// Package shardverify checks logical shard replicas without updating metadata.
// It is shared by shard verify, stripe validate, and recovery planning.
package shardverify

import (
	"fmt"
	"os"
	"strings"

	"github.com/ddy2006/packfs/internal/ec"
	"github.com/ddy2006/packfs/internal/location"
)

const (
	StatusOK               = "ok"
	StatusMissing          = "missing"
	StatusSizeMismatch     = "size_mismatch"
	StatusChecksumMismatch = "checksum_mismatch"
	StatusMissingChecksum  = "missing_checksum"
	StatusUnreadable       = "unreadable"
	StatusNeedStage        = "need_stage"
	StatusSkipped          = "skipped"
	StatusNoReplica        = "no_replica"
	StatusNoUsableReplica  = "no_usable_replica"
	StatusNotReady         = "not_ready"
)

// ReplicaResult is one replica attempt.
type ReplicaResult struct {
	Kind     string `json:"kind"`
	NodeIP   string `json:"node_ip,omitempty"`
	State    string `json:"state"`
	Priority int    `json:"priority"`
	Path     string `json:"path,omitempty"`
	Status   string `json:"status"`
	Detail   string `json:"detail,omitempty"`
}

// Result is the verification result of one logical shard.
type Result struct {
	LogicalPath string          `json:"logical_path"`
	Type        string          `json:"type"`
	Pos         int             `json:"pos"`
	Checksum    string          `json:"checksum,omitempty"`
	OK          bool            `json:"ok"`
	Status      string          `json:"status"`
	Replicas    []ReplicaResult `json:"replicas"`
}

// Check verifies every replica in priority order. A shard is valid when at
// least one online local replica passes. DATA and EC compare BLAKE3-256 checksums when
// checksum is set; PAD only checks that it exists and is zero bytes.
func Check(sh location.ShardPath, checksum bool) Result {
	res := Result{
		LogicalPath: sh.LogicalPath,
		Type:        sh.Type,
		Pos:         sh.Pos,
		Checksum:    sh.Checksum,
		Replicas:    make([]ReplicaResult, 0, len(sh.Replicas)),
	}
	for _, replica := range sh.Replicas {
		rr := checkReplica(sh, replica, checksum)
		res.Replicas = append(res.Replicas, rr)
		if rr.Status == StatusOK {
			res.OK = true
			res.Status = StatusOK
			return res
		}
	}
	res.Status = aggregateStatus(res.Replicas)
	return res
}

func checkReplica(sh location.ShardPath, r location.ReplicaPath, checksum bool) ReplicaResult {
	rr := ReplicaResult{
		Kind: r.Kind, NodeIP: r.NodeIP, State: r.State,
		Priority: r.Priority, Path: r.Path,
	}
	if strings.HasPrefix(r.Reason, "NEED_STAGE") {
		rr.Status = StatusNeedStage
		rr.Detail = r.Reason
		return rr
	}
	if r.State == "offline" {
		rr.Status = StatusNeedStage
		rr.Detail = "replica state is offline"
		return rr
	}
	if r.State != "online" {
		rr.Status = StatusSkipped
		rr.Detail = "replica state is " + r.State
		return rr
	}
	if r.Path == "" {
		rr.Status = StatusMissing
		rr.Detail = "empty replica path"
		return rr
	}
	info, err := os.Stat(r.Path)
	if err != nil {
		rr.Status = StatusMissing
		rr.Detail = err.Error()
		return rr
	}
	if info.IsDir() {
		rr.Status = StatusUnreadable
		rr.Detail = "path is a directory"
		return rr
	}
	if sh.Type == "PAD" {
		if info.Size() != 0 {
			rr.Status = StatusSizeMismatch
			rr.Detail = fmt.Sprintf("PAD size is %d, want 0", info.Size())
			return rr
		}
		rr.Status = StatusOK
		return rr
	}
	if sh.FileSize > 0 && info.Size() != sh.FileSize {
		rr.Status = StatusSizeMismatch
		rr.Detail = fmt.Sprintf("expected %d got %d", sh.FileSize, info.Size())
		return rr
	}
	if !checksum {
		rr.Status = StatusOK
		return rr
	}
	if sh.Checksum == "" {
		rr.Status = StatusMissingChecksum
		rr.Detail = "metadata has no checksum"
		return rr
	}
	sum, err := ec.ChecksumFile(r.Path)
	if err != nil {
		rr.Status = StatusUnreadable
		rr.Detail = err.Error()
		return rr
	}
	if sum != sh.Checksum {
		rr.Status = StatusChecksumMismatch
		rr.Detail = "checksum mismatch"
		return rr
	}
	rr.Status = StatusOK
	return rr
}

func aggregateStatus(replicas []ReplicaResult) string {
	if len(replicas) == 0 {
		return StatusNoReplica
	}
	needStage := false
	skipped := false
	for _, r := range replicas {
		switch r.Status {
		case StatusNeedStage:
			needStage = true
		case StatusSkipped:
			skipped = true
		}
	}
	switch {
	case needStage:
		return StatusNeedStage
	case skipped:
		return StatusNotReady
	default:
		return StatusNoUsableReplica
	}
}

// Failures returns replicas that did not pass. Skipped and NEED_STAGE replicas
// are included so callers can report why a shard is not usable.
func (r Result) Failures() []ReplicaResult {
	out := make([]ReplicaResult, 0, len(r.Replicas))
	for _, replica := range r.Replicas {
		if replica.Status != StatusOK {
			out = append(out, replica)
		}
	}
	return out
}
