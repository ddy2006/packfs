package ec

import (
	"bytes"
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReconstructSelectedMinimalSurvivorsData(t *testing.T) {
	dir := t.TempDir()
	k, m := 8, 4
	chunk := MinChunkSize

	dataPaths := make([]string, k)
	data := make([][]byte, k)
	sizes := make([]int, k)
	for i := 0; i < k; i++ {
		sizes[i] = MinChunkSize + i*17
		dataPaths[i] = filepath.Join(dir, fmt.Sprintf("d%d", i))
		data[i] = writePattern(t, dataPaths[i], sizes[i], byte(i+1))
	}
	ecPaths := make([]string, m)
	for i := 0; i < m; i++ {
		ecPaths[i] = filepath.Join(dir, fmt.Sprintf("e%d", i))
	}
	intSizes := make([]int64, k)
	for i, n := range sizes {
		intSizes[i] = int64(n)
	}
	padded, _, err := EncodeStripeStreamingHashed(dataPaths, intSizes, ecPaths, k, m, chunk)
	if err != nil {
		t.Fatal(err)
	}

	files := make([]StreamFile, k+m)
	for i := 0; i < k; i++ {
		files[i] = StreamFile{Path: dataPaths[i], Size: int64(sizes[i]), Type: 'D'}
	}
	for i := 0; i < m; i++ {
		files[k+i] = StreamFile{Path: ecPaths[i], Size: padded, Type: 'E'}
	}

	lostPos := 2
	unusedECPos := k + 3
	if err := os.Remove(dataPaths[lostPos]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ecPaths[3]); err != nil {
		t.Fatal(err)
	}

	survivors := make([]PositionedFile, 0, k)
	for pos := 0; pos < k+m && len(survivors) < k; pos++ {
		if pos == lostPos || pos == unusedECPos {
			continue
		}
		survivors = append(survivors, PositionedFile{Pos: pos, File: files[pos]})
	}
	if len(survivors) != k {
		t.Fatalf("survivors=%d want %d", len(survivors), k)
	}
	outputs := []PositionedFile{{Pos: lostPos, File: files[lostPos]}}
	want := map[int]string{lostPos: fmt.Sprintf("%x", checksum.Sum256(data[lostPos]))}

	if _, err := ReconstructStripeStreamingHashedSelected(survivors, outputs, k, m, padded, chunk,
		map[int]string{lostPos: "deadbeef"}); err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if _, err := os.Stat(dataPaths[lostPos]); !os.IsNotExist(err) {
		t.Fatalf("mismatched output should not be published, err=%v", err)
	}
	if _, err := os.Stat(dataPaths[lostPos] + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("mismatched temp should be removed, err=%v", err)
	}

	sums, err := ReconstructStripeStreamingHashedSelected(survivors, outputs, k, m, padded, chunk, want)
	if err != nil {
		t.Fatal(err)
	}
	if sums[lostPos] != want[lostPos] {
		t.Fatalf("sum=%s want=%s", sums[lostPos], want[lostPos])
	}
	got, err := os.ReadFile(dataPaths[lostPos])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data[lostPos]) {
		t.Fatal("recovered DATA differs")
	}
	if _, err := os.Stat(ecPaths[3]); !os.IsNotExist(err) {
		t.Fatalf("non-output EC position should not be written, err=%v", err)
	}
}

func TestReconstructSelectedSerialAndParallel(t *testing.T) {
	dir := t.TempDir()
	k, m := 4, 2
	chunk := MinChunkSize
	sizes := []int{MinChunkSize + 7, MinChunkSize + 3, MinChunkSize, MinChunkSize + 11}
	dataPaths := make([]string, k)
	data := make([][]byte, k)
	for i := 0; i < k; i++ {
		dataPaths[i] = filepath.Join(dir, fmt.Sprintf("d%d", i))
		data[i] = writePattern(t, dataPaths[i], sizes[i], byte(i+1))
	}
	ecPaths := make([]string, m)
	for i := 0; i < m; i++ {
		ecPaths[i] = filepath.Join(dir, fmt.Sprintf("e%d", i))
	}
	intSizes := make([]int64, k)
	for i, n := range sizes {
		intSizes[i] = int64(n)
	}
	padded, _, err := EncodeStripeStreamingHashed(dataPaths, intSizes, ecPaths, k, m, chunk)
	if err != nil {
		t.Fatal(err)
	}

	files := make([]StreamFile, k+m)
	for i := 0; i < k; i++ {
		files[i] = StreamFile{Path: dataPaths[i], Size: int64(sizes[i]), Type: 'D'}
	}
	for i := 0; i < m; i++ {
		files[k+i] = StreamFile{Path: ecPaths[i], Size: padded, Type: 'E'}
	}
	lostPos := 2
	survivors := []PositionedFile{
		{Pos: 0, File: files[0]},
		{Pos: 1, File: files[1]},
		{Pos: 3, File: files[3]},
		{Pos: k, File: files[k]},
	}
	outputs := []PositionedFile{{Pos: lostPos, File: files[lostPos]}}
	want := map[int]string{lostPos: fmt.Sprintf("%x", checksum.Sum256(data[lostPos]))}

	for _, procs := range []int{1, 4} {
		old := runtime.GOMAXPROCS(procs)
		_ = os.Remove(dataPaths[lostPos])
		sums, err := ReconstructStripeStreamingHashedSelected(survivors, outputs, k, m, padded, chunk, want)
		runtime.GOMAXPROCS(old)
		if err != nil {
			t.Fatalf("GOMAXPROCS=%d: %v", procs, err)
		}
		if sums[lostPos] != want[lostPos] {
			t.Fatalf("GOMAXPROCS=%d sum=%s want=%s", procs, sums[lostPos], want[lostPos])
		}
		got, err := os.ReadFile(dataPaths[lostPos])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, data[lostPos]) {
			t.Fatalf("GOMAXPROCS=%d recovered DATA differs", procs)
		}
	}
}

func TestReconstructSelectedMinimalSurvivorsEC(t *testing.T) {
	dir := t.TempDir()
	k, m := 4, 2
	chunk := MinChunkSize
	sizes := []int{MinChunkSize + 7, MinChunkSize + 3, MinChunkSize, MinChunkSize + 11}
	dataPaths := make([]string, k)
	for i := 0; i < k; i++ {
		dataPaths[i] = filepath.Join(dir, fmt.Sprintf("d%d", i))
		writePattern(t, dataPaths[i], sizes[i], byte(i+1))
	}
	ecPaths := make([]string, m)
	for i := 0; i < m; i++ {
		ecPaths[i] = filepath.Join(dir, fmt.Sprintf("e%d", i))
	}
	intSizes := make([]int64, k)
	for i, n := range sizes {
		intSizes[i] = int64(n)
	}
	padded, ecSums, err := EncodeStripeStreamingHashed(dataPaths, intSizes, ecPaths, k, m, chunk)
	if err != nil {
		t.Fatal(err)
	}
	ecData, err := os.ReadFile(ecPaths[1])
	if err != nil {
		t.Fatal(err)
	}

	files := make([]StreamFile, k+m)
	for i := 0; i < k; i++ {
		files[i] = StreamFile{Path: dataPaths[i], Size: int64(sizes[i]), Type: 'D'}
	}
	for i := 0; i < m; i++ {
		files[k+i] = StreamFile{Path: ecPaths[i], Size: padded, Type: 'E'}
	}

	lostPos := k + 1
	if err := os.Remove(ecPaths[1]); err != nil {
		t.Fatal(err)
	}
	survivors := make([]PositionedFile, 0, k)
	for pos := 0; pos < k; pos++ {
		survivors = append(survivors, PositionedFile{Pos: pos, File: files[pos]})
	}
	outputs := []PositionedFile{{Pos: lostPos, File: files[lostPos]}}
	want := map[int]string{lostPos: ecSums[1]}

	sums, err := ReconstructStripeStreamingHashedSelected(survivors, outputs, k, m, padded, chunk, want)
	if err != nil {
		t.Fatal(err)
	}
	if sums[lostPos] != ecSums[1] {
		t.Fatalf("sum=%s want=%s", sums[lostPos], ecSums[1])
	}
	got, err := os.ReadFile(ecPaths[1])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, ecData) {
		t.Fatal("recovered EC differs")
	}
}
