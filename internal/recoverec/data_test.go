package recoverec

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/ddy2006/packfs/internal/ec"
)

func TestMinimalSurvivorsLostData(t *testing.T) {
	k, m := 8, 4
	files := make([]ec.StreamFile, k+m)
	for i := range files {
		typ := byte('D')
		if i >= k {
			typ = 'E'
		}
		files[i] = ec.StreamFile{Path: fmt.Sprintf("p%d", i), Type: typ}
	}
	got := minimalSurvivors(files, 2, k)
	positions := make([]int, len(got))
	for i, s := range got {
		positions[i] = s.Pos
	}
	want := []int{0, 1, 3, 4, 5, 6, 7, 8}
	if !reflect.DeepEqual(positions, want) {
		t.Fatalf("positions=%v want %v", positions, want)
	}
}

func TestMinimalSurvivorsLostEC(t *testing.T) {
	k, m := 8, 4
	files := make([]ec.StreamFile, k+m)
	for i := range files {
		typ := byte('D')
		if i >= k {
			typ = 'E'
		}
		files[i] = ec.StreamFile{Path: fmt.Sprintf("p%d", i), Type: typ}
	}
	got := minimalSurvivors(files, 9, k)
	positions := make([]int, len(got))
	for i, s := range got {
		positions[i] = s.Pos
	}
	want := []int{0, 1, 2, 3, 4, 5, 6, 7}
	if !reflect.DeepEqual(positions, want) {
		t.Fatalf("positions=%v want %v", positions, want)
	}
}
