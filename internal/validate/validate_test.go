package validate

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ddy2006/packfs/internal/arcset"
	"github.com/ddy2006/packfs/internal/ec"
)

func TestValidateECChecksDataSHAInSamePass(t *testing.T) {
	dir := t.TempDir()
	k, m := 4, 2
	sizes := []int{2<<20 + 7, 1 << 20, 1<<20 + 3, 2 << 20}
	dataPaths := make([]string, k)
	data := make([][]byte, k)
	for i := 0; i < k; i++ {
		dataPaths[i] = filepath.Join(dir, fmt.Sprintf("d%d", i))
		data[i] = make([]byte, sizes[i])
		for j := range data[i] {
			data[i][j] = byte(i + 1)
		}
		if err := os.WriteFile(dataPaths[i], data[i], 0644); err != nil {
			t.Fatal(err)
		}
	}
	ecPaths := make([]string, m)
	for i := 0; i < m; i++ {
		ecPaths[i] = filepath.Join(dir, fmt.Sprintf("e%d", i))
	}
	dataSizes := make([]int64, k)
	for i, n := range sizes {
		dataSizes[i] = int64(n)
	}
	padded, err := ec.EncodeStripeStreaming(dataPaths, dataSizes, ecPaths, k, m, ec.MinChunkSize)
	if err != nil {
		t.Fatal(err)
	}

	group, stripe := 0, 0
	paddedMeta := map[string]any{"padded_size": float64(padded)}
	rows := make([]*arcset.ShardRow, 0, k+m)
	paths := map[string]string{}
	for pos := 0; pos < k; pos++ {
		sum := fmt.Sprintf("%x", sha256.Sum256(data[pos]))
		p := pos
		rows = append(rows, &arcset.ShardRow{
			GroupNo: &group, StripeSeq: &stripe, Pos: &p,
			Type: "DATA", FilePath: fmt.Sprintf("d%d", pos),
			FileSize: dataSizes[pos], SHA256: &sum, Metadata: paddedMeta,
		})
		paths[placementKey(group, stripe, pos)] = dataPaths[pos]
	}
	for pos := k; pos < k+m; pos++ {
		p := pos
		rows = append(rows, &arcset.ShardRow{
			GroupNo: &group, StripeSeq: &stripe, Pos: &p,
			Type: "EC", FilePath: fmt.Sprintf("e%d", pos-k),
			FileSize: padded, Metadata: paddedMeta,
		})
		paths[placementKey(group, stripe, pos)] = ecPaths[pos-k]
	}
	if err := validateEC(stripeMeta{k: k, m: m}, rows, paths, true, ec.DefaultChunkSize); err != nil {
		t.Fatalf("valid stripe should pass: %v", err)
	}

	if err := os.WriteFile(dataPaths[1], []byte{0xff}, 0644); err != nil {
		t.Fatal(err)
	}
	if err := validateEC(stripeMeta{k: k, m: m}, rows, paths, true, ec.DefaultChunkSize); err == nil {
		t.Fatal("mutated DATA should fail checksum validation")
	}
}
