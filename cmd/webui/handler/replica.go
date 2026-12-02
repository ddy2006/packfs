package handler

import (
	"time"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/shard"
)

// replicaResponse is the shared API representation of t_shard_replica.
type replicaResponse struct {
	ID        int64          `json:"id"`
	Kind      string         `json:"kind"`
	NodeIP    string         `json:"node_ip,omitempty"`
	Root      string         `json:"root"`
	RelPath   string         `json:"rel_path"`
	State     string         `json:"state"`
	Priority  int            `json:"priority"`
	Metadata  map[string]any `json:"metadata,omitempty"`
	LastCheck *time.Time     `json:"last_check,omitempty"`
}

func newDatasetReplicaResponse(r *shard.Replica) replicaResponse {
	resp := replicaResponse{
		ID:       int64(r.ID),
		Kind:     r.Kind,
		NodeIP:   r.NodeIP,
		Root:     r.Root,
		RelPath:  r.RelPath,
		State:    r.State,
		Priority: r.Priority,
		Metadata: r.Metadata,
	}
	if !r.LastCheck.IsZero() {
		t := r.LastCheck
		resp.LastCheck = &t
	}
	return resp
}

func newArcsetReplicaResponse(r *arcset.ReplicaRow) replicaResponse {
	return replicaResponse{
		ID:        r.ID,
		Kind:      r.Kind,
		NodeIP:    stringValue(r.NodeIP),
		Root:      r.Root,
		RelPath:   r.RelPath,
		State:     r.State,
		Priority:  r.Priority,
		Metadata:  r.Metadata,
		LastCheck: r.LastCheck,
	}
}

func stringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}
