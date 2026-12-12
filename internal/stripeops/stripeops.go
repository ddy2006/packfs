// Package stripeops implements read-only stripe queries for the CLI and API.
package stripeops

import (
	"context"
	"fmt"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ListOptions selects stripes for listing.
type ListOptions struct {
	ArcsetID int64
	Group    *int
	State    string
	Limit    int
	Offset   int
}

// ListItem is one stripe summary.
type ListItem struct {
	GroupNo    int    `json:"group_no"`
	StripeSeq  int    `json:"stripe_seq"`
	DataCount  int    `json:"data_count"`
	PadCount   int    `json:"pad_count"`
	ECCount    int    `json:"ec_count"`
	PaddedSize int64  `json:"padded_size"`
	ECState    string `json:"ec_state"`
	State      string `json:"state"`
}

// ListResult is the response of stripe list.
type ListResult struct {
	ArcsetID int64      `json:"arcset_id"`
	Stripes  []ListItem `json:"stripes"`
}

// List returns stripes with derived states.
func List(ctx context.Context, pool *pgxpool.Pool, opts ListOptions) (*ListResult, error) {
	if opts.ArcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	switch opts.State {
	case "", "open", "full", "ec_ready", "stale":
	default:
		return nil, fmt.Errorf("invalid state %q", opts.State)
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, opts.ArcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	cfg, err := ec.ParseConfig(metaString(a.Metadata, "ec"))
	if err != nil {
		return nil, fmt.Errorf("parse arcset ec: %w", err)
	}
	stripes, err := store.ListStripes(ctx, opts.ArcsetID, opts.Group)
	if err != nil {
		return nil, err
	}
	out := &ListResult{ArcsetID: opts.ArcsetID, Stripes: []ListItem{}}
	skipped := 0
	for _, st := range stripes {
		state := DerivedState(st, cfg.K, cfg.M)
		if !stateMatches(state, opts.State) {
			continue
		}
		if opts.Offset > 0 && skipped < opts.Offset {
			skipped++
			continue
		}
		if opts.Limit > 0 && len(out.Stripes) >= opts.Limit {
			break
		}
		out.Stripes = append(out.Stripes, ListItem{
			GroupNo: st.GroupNo, StripeSeq: st.StripeSeq,
			DataCount: st.DataCount, PadCount: st.PadCount, ECCount: st.ECCount,
			PaddedSize: st.PaddedSize, ECState: st.ECState, State: state,
		})
	}
	return out, nil
}

// ShowPosition is one position of a stripe.
type ShowPosition struct {
	Pos         int    `json:"pos"`
	Type        string `json:"type"`
	LogicalPath string `json:"logical_path,omitempty"`
	FileSize    int64  `json:"file_size,omitempty"`
	Checksum    string `json:"checksum,omitempty"`
	Replicas    int    `json:"replicas"`
	Online      int    `json:"online"`
	Offline     int    `json:"offline"`
	Staging     int    `json:"staging"`
}

// ShowResult is the complete layout of one stripe.
type ShowResult struct {
	ArcsetID   int64          `json:"arcset_id"`
	GroupNo    int            `json:"group_no"`
	StripeSeq  int            `json:"stripe_seq"`
	PaddedSize int64          `json:"padded_size"`
	ECState    string         `json:"ec_state"`
	State      string         `json:"state"`
	Positions  []ShowPosition `json:"positions"`
	Missing    []int          `json:"missing"`
}

// Show returns the position layout of one stripe without reading shard data.
func Show(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, group, stripeSeq int) (*ShowResult, error) {
	if arcsetID <= 0 {
		return nil, fmt.Errorf("arcset ID is required")
	}
	store := arcset.NewPGStore(pool)
	a, err := store.FindByIDBasic(ctx, arcsetID)
	if err != nil {
		return nil, fmt.Errorf("find arcset: %w", err)
	}
	cfg, err := ec.ParseConfig(metaString(a.Metadata, "ec"))
	if err != nil {
		return nil, fmt.Errorf("parse arcset ec: %w", err)
	}
	st, err := store.FindStripe(ctx, arcsetID, group, stripeSeq)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("stripe group=%d seq=%d not found", group, stripeSeq)
	}
	rows, err := store.ListStripeShards(ctx, st.ID)
	if err != nil {
		return nil, err
	}
	replicas, err := store.ListArcsetReplicas(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	byPos := map[int]*arcset.ShardRow{}
	for _, row := range rows {
		if row.Pos != nil {
			byPos[*row.Pos] = row
		}
	}
	out := &ShowResult{
		ArcsetID: arcsetID, GroupNo: group, StripeSeq: stripeSeq,
		PaddedSize: st.PaddedSize, ECState: st.ECState,
		State: DerivedState(st, cfg.K, cfg.M),
	}
	for pos := 0; pos < cfg.K+cfg.M; pos++ {
		row := byPos[pos]
		if row == nil {
			out.Positions = append(out.Positions, ShowPosition{Pos: pos, Type: "missing"})
			out.Missing = append(out.Missing, pos)
			continue
		}
		item := ShowPosition{
			Pos: pos, Type: row.Type, LogicalPath: row.FilePath, FileSize: row.FileSize,
		}
		if row.Checksum != nil {
			item.Checksum = *row.Checksum
		}
		for _, r := range replicas[row.ID] {
			item.Replicas++
			switch r.State {
			case "online":
				item.Online++
			case "offline":
				item.Offline++
			case "staging":
				item.Staging++
			}
		}
		out.Positions = append(out.Positions, item)
	}
	return out, nil
}

// DerivedState returns open/full/ec_ready/stale for one stripe.
func DerivedState(st *arcset.StripeRow, k, m int) string {
	if st == nil {
		return "missing"
	}
	if st.ECState == "stale" {
		return "stale"
	}
	if st.DataCount+st.PadCount < k {
		return "open"
	}
	if m > 0 && st.ECCount == m && st.ECState == "ready" {
		return "ec_ready"
	}
	return "full"
}

func stateMatches(state, filter string) bool {
	switch filter {
	case "":
		return true
	case "full":
		return state == "full" || state == "ec_ready"
	case "ec_ready":
		return state == "ec_ready"
	default:
		return state == filter
	}
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}
