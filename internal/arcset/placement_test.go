package arcset

import "testing"

func TestPartitionFor(t *testing.T) {
	cases := []struct {
		layout string
		group  int
		pos    int
		stripe int
		k, m   int
		want   int
	}{
		{"raid3", 0, 0, 0, 4, 2, 0},
		{"raid3", 0, 3, 5, 4, 2, 3},
		{"raid3", 2, 1, 7, 4, 2, 13},
		{"raid5", 0, 0, 0, 4, 2, 0},
		{"raid5", 0, 0, 1, 4, 2, 1},
		{"raid5", 0, 3, 1, 4, 2, 4},
		{"raid5", 0, 5, 1, 4, 2, 0},
		{"raid5", 1, 2, 4, 4, 2, 6},
	}
	for _, tc := range cases {
		got := PartitionFor(tc.layout, tc.group, tc.pos, tc.stripe, tc.k, tc.m)
		if got != tc.want {
			t.Fatalf("%s group=%d pos=%d stripe=%d k=%d m=%d: got %d, want %d",
				tc.layout, tc.group, tc.pos, tc.stripe, tc.k, tc.m, got, tc.want)
		}
	}
}
