package ec

import (
	"fmt"
	"github.com/ddy2006/packfs/internal/checksum"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyStripeStreamingHashedDataSums(t *testing.T) {
	dir := t.TempDir()
	k, m := 4, 2
	sizes := []int{2<<20 + 17, 1 << 20, 1<<20 + 5, 3<<20 + 3}
	chunk := MinChunkSize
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
	dataSizes := make([]int64, k)
	for i, n := range sizes {
		dataSizes[i] = int64(n)
	}
	padded, err := EncodeStripeStreaming(dataPaths, dataSizes, ecPaths, k, m, chunk)
	if err != nil {
		t.Fatal(err)
	}
	files := make([]StreamFile, k+m)
	for i := 0; i < k; i++ {
		files[i] = StreamFile{Path: dataPaths[i], Size: dataSizes[i], Type: 'D'}
	}
	for i := 0; i < m; i++ {
		files[k+i] = StreamFile{Path: ecPaths[i], Size: padded, Type: 'E'}
	}

	sums, ok, err := VerifyStripeStreamingHashed(files, k, m, padded, chunk)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("valid stripe should verify")
	}
	for i := 0; i < k; i++ {
		want := fmt.Sprintf("%x", checksum.Sum256(data[i]))
		if sums[i] != want {
			t.Fatalf("DATA[%d] hash=%s want=%s", i, sums[i], want)
		}
	}

	// Mutating one DATA shard must fail RS verification and change its hash.
	f, err := os.OpenFile(dataPaths[1], os.O_WRONLY, 0644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0xff}, 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	sums, ok, err = VerifyStripeStreamingHashed(files, k, m, padded, chunk)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("mutated stripe should not verify")
	}
	if sums[1] == fmt.Sprintf("%x", checksum.Sum256(data[1])) {
		t.Fatal("mutated DATA hash should differ")
	}
}
