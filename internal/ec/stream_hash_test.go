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

func TestEncodeStripeStreamingHashedMatchesLegacy(t *testing.T) {
	cases := []struct {
		name  string
		k, m  int
		sizes []int
	}{
		{
			name: "k4m2", k: 4, m: 2,
			sizes: []int{2<<20 + 17, 1 << 20, 1<<20 + 5, 3<<20 + 3},
		},
		{
			name: "k8m4", k: 8, m: 4,
			sizes: []int{
				2<<20 + 17, 1 << 20, 1<<20 + 5, 3<<20 + 3,
				2 << 20, 1<<20 + 1, 2<<20 + 9, 3 << 20,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runEncodeHashedMatchesLegacy(t, tc.k, tc.m, tc.sizes)
		})
	}
}

func TestEncodeStripeStreamingHashedSerialMatchesLegacy(t *testing.T) {
	old := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(old)
	runEncodeHashedMatchesLegacy(t, 4, 2,
		[]int{2<<20 + 17, 1 << 20, 1<<20 + 5, 3<<20 + 3})
}

func runEncodeHashedMatchesLegacy(t *testing.T, k, m int, sizes []int) {
	t.Helper()
	if len(sizes) != k {
		t.Fatalf("sizes=%d want k=%d", len(sizes), k)
	}
	dir := t.TempDir()
	chunk := MinChunkSize
	dataPaths := make([]string, k)
	for i := 0; i < k; i++ {
		dataPaths[i] = filepath.Join(dir, fmt.Sprintf("d%d", i))
		writePattern(t, dataPaths[i], sizes[i], byte(i+1))
	}
	legacyDir := filepath.Join(dir, "legacy")
	streamDir := filepath.Join(dir, "stream")
	if err := os.MkdirAll(legacyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(streamDir, 0755); err != nil {
		t.Fatal(err)
	}
	legacyPaths := make([]string, m)
	streamPaths := make([]string, m)
	for i := 0; i < m; i++ {
		legacyPaths[i] = filepath.Join(legacyDir, fmt.Sprintf("e%d", i))
		streamPaths[i] = filepath.Join(streamDir, fmt.Sprintf("e%d", i))
	}
	intSizes := make([]int64, k)
	for i, n := range sizes {
		intSizes[i] = int64(n)
	}
	if _, err := EncodeStripeStreaming(dataPaths, intSizes, legacyPaths, k, m, chunk); err != nil {
		t.Fatal(err)
	}
	padded, sums, err := EncodeStripeStreamingHashed(dataPaths, intSizes, streamPaths, k, m, chunk)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != m {
		t.Fatalf("sums=%d want %d", len(sums), m)
	}
	for i := 0; i < m; i++ {
		legacy, err := os.ReadFile(legacyPaths[i])
		if err != nil {
			t.Fatal(err)
		}
		stream, err := os.ReadFile(streamPaths[i])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(legacy, stream) {
			t.Fatalf("EC[%d] differs", i)
		}
		want, err := ChecksumFile(streamPaths[i])
		if err != nil {
			t.Fatal(err)
		}
		if sums[i] != want {
			t.Fatalf("EC[%d] hash=%s want=%s", i, sums[i], want)
		}
		if int64(len(stream)) != padded {
			t.Fatalf("EC[%d] size=%d padded=%d", i, len(stream), padded)
		}
	}
}

func TestReconstructHashedChecksExpectedBeforePublish(t *testing.T) {
	dir := t.TempDir()
	k, m := 4, 2
	sizes := []int{MinChunkSize + 7, MinChunkSize + 3, MinChunkSize, MinChunkSize + 11}
	chunk := MinChunkSize
	dataPaths := make([]string, k)
	data := make([][]byte, k)
	for i := 0; i < k; i++ {
		dataPaths[i] = filepath.Join(dir, "d"+string(rune('0'+i)))
		data[i] = writePattern(t, dataPaths[i], sizes[i], byte(i+1))
	}
	ecPaths := make([]string, m)
	for i := 0; i < m; i++ {
		ecPaths[i] = filepath.Join(dir, "e"+string(rune('0'+i)))
	}
	intSizes := make([]int64, k)
	for i, n := range sizes {
		intSizes[i] = int64(n)
	}
	padded, ecSums, err := EncodeStripeStreamingHashed(dataPaths, intSizes, ecPaths, k, m, chunk)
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
	if err := os.Remove(dataPaths[2]); err != nil {
		t.Fatal(err)
	}
	expected := map[int]string{
		2: fmt.Sprintf("%x", checksum.Sum256(data[2])),
	}
	sums, err := ReconstructStripeStreamingHashed(files, intSizes, k, m, padded, chunk, "data", expected)
	if err != nil {
		t.Fatal(err)
	}
	if sums[2] != expected[2] {
		t.Fatalf("sums[2]=%s want=%s", sums[2], expected[2])
	}
	got, err := os.ReadFile(dataPaths[2])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data[2]) {
		t.Fatalf("recovered DATA differs")
	}

	if err := os.Remove(dataPaths[1]); err != nil {
		t.Fatal(err)
	}
	bad := map[int]string{1: "deadbeef"}
	if _, err := ReconstructStripeStreamingHashed(files, intSizes, k, m, padded, chunk, "data", bad); err == nil {
		t.Fatal("expected checksum mismatch")
	}
	if _, err := os.Stat(dataPaths[1]); !os.IsNotExist(err) {
		t.Fatalf("mismatched output should not be published, err=%v", err)
	}
	if _, err := os.Stat(dataPaths[1] + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("temp file should be removed, err=%v", err)
	}

	if err := os.Remove(ecPaths[1]); err != nil {
		t.Fatal(err)
	}
	ecExpected := map[int]string{k + 1: ecSums[1]}
	s, err := ReconstructStripeStreamingHashed(files, intSizes, k, m, padded, chunk, "ec", ecExpected)
	if err != nil {
		t.Fatal(err)
	}
	if s[k+1] != ecSums[1] {
		t.Fatalf("recovered EC hash=%s want=%s", s[k+1], ecSums[1])
	}
	if err := os.Remove(ecPaths[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := ReconstructStripeStreamingHashed(files, intSizes, k, m, padded, chunk, "ec",
		map[int]string{k: "deadbeef"}); err == nil {
		t.Fatal("expected EC checksum mismatch")
	}
	if _, err := os.Stat(ecPaths[0]); !os.IsNotExist(err) {
		t.Fatalf("mismatched EC output should not be published, err=%v", err)
	}
}
