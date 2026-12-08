package builddata

import (
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
)

func TestPositionUsesLogicalOrder(t *testing.T) {
	cases := []struct {
		name       string
		layout     string
		seq        int
		wantGroup  int
		wantStripe int
		wantPos    int
		wantPart   int
	}{
		{name: "first", layout: "raid3", seq: 0, wantGroup: 0, wantStripe: 0, wantPos: 0, wantPart: 0},
		{name: "same-stripe", layout: "raid3", seq: 3, wantGroup: 0, wantStripe: 0, wantPos: 3, wantPart: 3},
		{name: "next-stripe", layout: "raid3", seq: 5, wantGroup: 0, wantStripe: 1, wantPos: 1, wantPart: 1},
		{name: "next-group", layout: "raid3", seq: 12, wantGroup: 1, wantStripe: 0, wantPos: 0, wantPart: 6},
		{name: "last", layout: "raid3", seq: 23, wantGroup: 1, wantStripe: 2, wantPos: 3, wantPart: 9},
		{name: "raid5-next-stripe", layout: "raid5", seq: 5, wantGroup: 0, wantStripe: 1, wantPos: 1, wantPart: 2},
		{name: "raid5-last", layout: "raid5", seq: 23, wantGroup: 1, wantStripe: 2, wantPos: 3, wantPart: 11},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			im := &Importer{
				k: 4, m: 2, groupCount: 2, stripesPerGroup: 3, layout: tc.layout,
				baseOrder: map[string]int64{"ds": 0},
			}
			group, stripe, pos, part, err := im.position(arcset.RelationDatasetRow{UID: "ds"}, tc.seq)
			if err != nil {
				t.Fatalf("position: %v", err)
			}
			if group != tc.wantGroup || stripe != tc.wantStripe || pos != tc.wantPos || part != tc.wantPart {
				t.Fatalf("seq=%d got group=%d stripe=%d pos=%d partition=%d, want %d/%d/%d/%d",
					tc.seq, group, stripe, pos, part,
					tc.wantGroup, tc.wantStripe, tc.wantPos, tc.wantPart)
			}
		})
	}
}

func TestPositionUsesPrecedingDatasetCounts(t *testing.T) {
	im := &Importer{
		k: 4, m: 0, groupCount: 2, stripesPerGroup: 3, layout: "raid3",
		baseOrder: map[string]int64{"a": 0, "b": 5},
	}
	group, stripe, pos, part, err := im.position(arcset.RelationDatasetRow{UID: "b"}, 1)
	if err != nil {
		t.Fatalf("position: %v", err)
	}
	// global order 6 -> stripe 1, pos 2
	if group != 0 || stripe != 1 || pos != 2 || part != 2 {
		t.Fatalf("got group=%d stripe=%d pos=%d partition=%d", group, stripe, pos, part)
	}
}

func TestPositionRejectsOverflow(t *testing.T) {
	im := &Importer{
		k: 4, m: 0, groupCount: 1, stripesPerGroup: 2, layout: "raid3",
		baseOrder: map[string]int64{"ds": 0},
	}
	if _, _, _, _, err := im.position(arcset.RelationDatasetRow{UID: "ds"}, 8); err == nil {
		t.Fatal("expected capacity error")
	}
}
