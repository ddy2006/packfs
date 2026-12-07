package arcset

import "time"

// StripeRow is one row of t_stripe joined with its shard counts from v_stripe.
type StripeRow struct {
	ID         int64
	ArcsetID   int64
	GroupNo    int
	StripeSeq  int
	PaddedSize int64
	ECState    string
	Metadata   map[string]any
	CreatedAt  time.Time
	UpdatedAt  time.Time

	DataCount int
	ECCount   int
	PadCount  int
	MinPos    *int
	MaxPos    *int
}

// Full reports whether the stripe has k DATA/PAD positions.
func (s *StripeRow) Full(k int) bool {
	return s != nil && s.DataCount+s.PadCount >= k
}

// ECReady reports whether all m EC positions are present and ready.
func (s *StripeRow) ECReady(k, m int) bool {
	return s != nil && s.Full(k) && s.ECCount == m && s.ECState == "ready"
}

// Stale reports whether the stripe is marked stale.
func (s *StripeRow) Stale() bool {
	return s != nil && s.ECState == "stale"
}
