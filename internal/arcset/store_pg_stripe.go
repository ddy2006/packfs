package arcset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const stripeSelect = `SELECT s.id, s.arcset, s.group_no, s.stripe_seq,
	s.padded_size, s.ec_state, COALESCE(s.metadata,'{}'::jsonb),
	s.created_at, s.updated_at,
	v.data_count, v.ec_count, v.pad_count, v.min_pos, v.max_pos
	FROM t_stripe s
	JOIN v_stripe v ON v.id = s.id`

func scanStripe(row pgx.Row) (*StripeRow, error) {
	st := &StripeRow{}
	var metadata []byte
	err := row.Scan(&st.ID, &st.ArcsetID, &st.GroupNo, &st.StripeSeq,
		&st.PaddedSize, &st.ECState, &metadata, &st.CreatedAt, &st.UpdatedAt,
		&st.DataCount, &st.ECCount, &st.PadCount, &st.MinPos, &st.MaxPos)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("scan stripe: %w", err)
	}
	st.Metadata = map[string]any{}
	if len(metadata) > 0 {
		_ = json.Unmarshal(metadata, &st.Metadata)
	}
	return st, nil
}

func scanStripeRows(rows pgx.Rows) ([]*StripeRow, error) {
	var out []*StripeRow
	for rows.Next() {
		st, err := scanStripe(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// FindStripe returns one stripe by (arcset, group, seq).
func (s *PGStore) FindStripe(ctx context.Context, arcsetID int64, groupNo, stripeSeq int) (*StripeRow, error) {
	return scanStripe(s.Pool.QueryRow(ctx,
		stripeSelect+` WHERE s.arcset=$1 AND s.group_no=$2 AND s.stripe_seq=$3`,
		arcsetID, groupNo, stripeSeq))
}

// FindStripeByID returns one stripe by id.
func (s *PGStore) FindStripeByID(ctx context.Context, id int64) (*StripeRow, error) {
	return scanStripe(s.Pool.QueryRow(ctx, stripeSelect+` WHERE s.id=$1`, id))
}

// ListStripes returns stripes of an arcset ordered by group and stripe
// sequence. A nil group lists all groups.
func (s *PGStore) ListStripes(ctx context.Context, arcsetID int64, groupNo *int) ([]*StripeRow, error) {
	query := stripeSelect + ` WHERE s.arcset=$1`
	args := []any{arcsetID}
	if groupNo != nil {
		args = append(args, *groupNo)
		query += ` AND s.group_no=$2`
	}
	query += ` ORDER BY s.group_no, s.stripe_seq`
	rows, err := s.Pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list stripes: %w", err)
	}
	defer rows.Close()
	return scanStripeRows(rows)
}

// EnsureStripe creates a stripe when it does not exist. New stripes are
// pending when the arcset has parity shards (m>0), otherwise none.
func (s *PGStore) EnsureStripe(ctx context.Context, arcsetID int64, groupNo, stripeSeq int) (*StripeRow, error) {
	state, err := s.newStripeState(ctx, arcsetID)
	if err != nil {
		return nil, err
	}
	_, err = s.Pool.Exec(ctx,
		`INSERT INTO t_stripe (arcset, group_no, stripe_seq, ec_state)
		 VALUES ($1,$2,$3,$4)
		 ON CONFLICT (arcset, group_no, stripe_seq)
		 DO UPDATE SET updated_at = now()`,
		arcsetID, groupNo, stripeSeq, state)
	if err != nil {
		return nil, fmt.Errorf("ensure stripe group=%d seq=%d: %w", groupNo, stripeSeq, err)
	}
	return s.FindStripe(ctx, arcsetID, groupNo, stripeSeq)
}

func (s *PGStore) newStripeState(ctx context.Context, arcsetID int64) (string, error) {
	var ec string
	err := s.Pool.QueryRow(ctx,
		`SELECT COALESCE(metadata->>'ec','') FROM t_arcset WHERE id=$1`, arcsetID).Scan(&ec)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("arcset %d not found", arcsetID)
	}
	if err != nil {
		return "", fmt.Errorf("load arcset ec metadata: %w", err)
	}
	parts := strings.SplitN(ec, "+", 2)
	if len(parts) == 2 {
		m, err := strconv.Atoi(parts[1])
		if err == nil && m > 0 {
			return "pending", nil
		}
	}
	return "none", nil
}

// SetStripeECState updates the stored parity state.
func (s *PGStore) SetStripeECState(ctx context.Context, stripeID int64, state string) error {
	switch state {
	case "none", "pending", "ready", "stale":
	default:
		return fmt.Errorf("invalid stripe ec_state %q", state)
	}
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_stripe SET ec_state=$2, updated_at=now() WHERE id=$1`, stripeID, state)
	if err != nil {
		return fmt.Errorf("set stripe ec_state: %w", err)
	}
	return nil
}

// SetStripePaddedSize records the encoded stripe size.
func (s *PGStore) SetStripePaddedSize(ctx context.Context, stripeID int64, padded int64) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_stripe SET padded_size=$2, updated_at=now() WHERE id=$1`, stripeID, padded)
	if err != nil {
		return fmt.Errorf("set stripe padded_size: %w", err)
	}
	return nil
}

// MarkStripeStale marks a stripe stale. Call it only when the stripe already
// had EC rows or was ready/stale.
func (s *PGStore) MarkStripeStale(ctx context.Context, stripeID int64) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_stripe SET ec_state='stale', updated_at=now() WHERE id=$1`, stripeID)
	if err != nil {
		return fmt.Errorf("mark stripe stale: %w", err)
	}
	return nil
}

// DeleteECShardsForStripe removes EC rows of one stripe.
func (s *PGStore) DeleteECShardsForStripe(ctx context.Context, stripeID int64) (int64, error) {
	res, err := s.Pool.Exec(ctx,
		`DELETE FROM t_shard WHERE stripe=$1 AND type='EC'`, stripeID)
	if err != nil {
		return 0, fmt.Errorf("delete EC shards: %w", err)
	}
	return res.RowsAffected(), nil
}

// DeletePADShardsForStripe removes PAD rows of one stripe.
func (s *PGStore) DeletePADShardsForStripe(ctx context.Context, stripeID int64) (int64, error) {
	res, err := s.Pool.Exec(ctx,
		`DELETE FROM t_shard WHERE stripe=$1 AND type='PAD'`, stripeID)
	if err != nil {
		return 0, fmt.Errorf("delete PAD shards: %w", err)
	}
	return res.RowsAffected(), nil
}

// TouchStripe updates updated_at without changing state.
func (s *PGStore) TouchStripe(ctx context.Context, stripeID int64) error {
	_, err := s.Pool.Exec(ctx,
		`UPDATE t_stripe SET updated_at=$2 WHERE id=$1`, stripeID, time.Now())
	if err != nil {
		return fmt.Errorf("touch stripe: %w", err)
	}
	return nil
}
