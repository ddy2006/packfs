package ec

import (
	"fmt"
	"io"
	"os"

	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/klauspost/reedsolomon"
)

// EncodeStripeStreamingHashed encodes k DATA files into m EC files with
// reusable chunk buffers and computes each EC file's SHA-256 on the write path.
func EncodeStripeStreamingHashed(dataPaths []string, dataSizes []int64, ecPaths []string,
	k, m, chunkSize int) (int64, []string, error) {
	if m <= 0 {
		return 0, nil, fmt.Errorf("m must be positive for EC encoding")
	}
	if len(dataPaths) != k || len(dataSizes) != k || len(ecPaths) != m {
		return 0, nil, fmt.Errorf("invalid stripe shape: data=%d sizes=%d ec=%d k=%d m=%d",
			len(dataPaths), len(dataSizes), len(ecPaths), k, m)
	}
	if err := ValidateChunkSize(chunkSize); err != nil {
		return 0, nil, err
	}

	var padded int64
	for _, n := range dataSizes {
		if n > padded {
			padded = n
		}
	}

	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return 0, nil, fmt.Errorf("create RS encoder: %w", err)
	}

	dataFiles := make([]*os.File, k)
	defer func() {
		for _, f := range dataFiles {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	for i, p := range dataPaths {
		if p == "" {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return 0, nil, fmt.Errorf("open data shard %q: %w", p, err)
		}
		dataFiles[i] = f
	}

	outs := make([]*shardio.AtomicWriter, m)
	defer func() {
		for _, out := range outs {
			if out != nil {
				out.Abort()
			}
		}
	}()
	for i, p := range ecPaths {
		if p == "" {
			return 0, nil, fmt.Errorf("empty EC output path at position %d", i)
		}
		out, err := shardio.NewAtomicWriter(p, 0644)
		if err != nil {
			return 0, nil, fmt.Errorf("create EC temp %q: %w", p, err)
		}
		outs[i] = out
	}

	pool := shardio.NewBufferPool(chunkSize)
	bufs := make([][]byte, k+m)
	for i := range bufs {
		bufs[i] = pool.Get()
	}
	defer func() {
		for _, b := range bufs {
			pool.Put(b)
		}
	}()

	for off := int64(0); off < padded; off += int64(chunkSize) {
		n := int64(chunkSize)
		if padded-off < n {
			n = padded - off
		}
		for i := 0; i < k; i++ {
			buf := bufs[i][:n]
			clear(buf)
			if f := dataFiles[i]; f != nil && off < dataSizes[i] {
				want := n
				if dataSizes[i]-off < want {
					want = dataSizes[i] - off
				}
				if _, err := f.ReadAt(buf[:want], off); err != nil && err != io.EOF {
					return 0, nil, fmt.Errorf("read data shard %q: %w", dataPaths[i], err)
				}
			}
			bufs[i] = buf
		}
		for i := 0; i < m; i++ {
			bufs[k+i] = bufs[k+i][:n]
		}
		if err := enc.Encode(bufs); err != nil {
			return 0, nil, fmt.Errorf("encode chunk at %d: %w", off, err)
		}
		for i := 0; i < m; i++ {
			if _, err := outs[i].Write(bufs[k+i][:n]); err != nil {
				return 0, nil, fmt.Errorf("write EC temp: %w", err)
			}
		}
	}

	sums := make([]string, m)
	for i, out := range outs {
		if err := out.SyncClose(); err != nil {
			return 0, nil, fmt.Errorf("sync EC temp: %w", err)
		}
		sums[i] = out.Hash()
	}
	for _, out := range outs {
		if err := out.Commit(); err != nil {
			return 0, nil, fmt.Errorf("rename EC temp: %w", err)
		}
	}
	return padded, sums, nil
}

// ReconstructStripeStreamingHashed rebuilds missing shards with reusable
// buffers and computes SHA-256 for every output on the write path. Expected
// hashes are checked before any output is published.
func ReconstructStripeStreamingHashed(files []StreamFile, originalSizes []int64, k, m int,
	paddedSize int64, chunkSize int, target string, expected map[int]string) ([]string, error) {
	if len(files) != k+m {
		return nil, fmt.Errorf("expected %d files, got %d", k+m, len(files))
	}
	if err := ValidateChunkSize(chunkSize); err != nil {
		return nil, err
	}
	if target != "data" && target != "ec" && target != "all" {
		return nil, fmt.Errorf("target must be data, ec, or all")
	}
	if m == 0 {
		return nil, fmt.Errorf("m must be positive for EC reconstruction")
	}

	open := make([]*os.File, k+m)
	missing := make([]bool, k+m)
	defer func() {
		for _, f := range open {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	avail := 0
	for i, sf := range files {
		if sf.Path == "" {
			missing[i] = true
			continue
		}
		f, err := os.Open(sf.Path)
		if err != nil {
			if os.IsNotExist(err) {
				missing[i] = true
				continue
			}
			return nil, fmt.Errorf("open shard %q: %w", sf.Path, err)
		}
		open[i] = f
		avail++
	}
	if avail < k {
		return nil, fmt.Errorf("need at least %d shards, got %d", k, avail)
	}

	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return nil, fmt.Errorf("create RS encoder: %w", err)
	}

	outs := make([]*shardio.AtomicWriter, k+m)
	defer func() {
		for _, out := range outs {
			if out != nil {
				out.Abort()
			}
		}
	}()
	for i := range files {
		if !missing[i] {
			continue
		}
		if i < k && target == "ec" {
			continue
		}
		if i >= k && target == "data" {
			continue
		}
		out, err := shardio.NewAtomicWriter(files[i].Path, 0644)
		if err != nil {
			return nil, fmt.Errorf("create recovery temp: %w", err)
		}
		outs[i] = out
	}

	pool := shardio.NewBufferPool(chunkSize)
	bufs := make([][]byte, k+m)
	for i := range bufs {
		bufs[i] = pool.Get()
	}
	defer func() {
		for _, b := range bufs {
			pool.Put(b)
		}
	}()

	for off := int64(0); off < paddedSize; off += int64(chunkSize) {
		n := int64(chunkSize)
		if paddedSize-off < n {
			n = paddedSize - off
		}
		for i := 0; i < k+m; i++ {
			if missing[i] {
				bufs[i] = nil
				continue
			}
			buf := bufs[i][:n]
			clear(buf)
			want := n
			if i < k && originalSizes[i] > 0 && off+want > originalSizes[i] {
				want = originalSizes[i] - off
				if want < 0 {
					want = 0
				}
			}
			if files[i].Type == 'P' {
				want = 0
			}
			if want > 0 {
				if _, err := open[i].ReadAt(buf[:want], off); err != nil && err != io.EOF {
					return nil, fmt.Errorf("read shard %q: %w", files[i].Path, err)
				}
			}
			bufs[i] = buf
		}
		if err := enc.Reconstruct(bufs); err != nil {
			return nil, fmt.Errorf("reconstruct chunk at %d: %w", off, err)
		}
		for i := 0; i < k+m; i++ {
			out := outs[i]
			if out == nil {
				continue
			}
			buf := bufs[i]
			writeN := int64(len(buf))
			if i < k && off+writeN > originalSizes[i] {
				writeN = originalSizes[i] - off
				if writeN < 0 {
					writeN = 0
				}
			}
			if _, err := out.Write(buf[:writeN]); err != nil {
				return nil, fmt.Errorf("write recovered shard: %w", err)
			}
		}
	}

	sums := make([]string, k+m)
	for i, out := range outs {
		if out == nil {
			continue
		}
		if err := out.SyncClose(); err != nil {
			return nil, fmt.Errorf("sync recovered shard: %w", err)
		}
		sums[i] = out.Hash()
	}
	for pos, want := range expected {
		if want == "" {
			continue
		}
		if pos < 0 || pos >= len(sums) || sums[pos] == "" {
			return nil, fmt.Errorf("no recovered output for expected position %d", pos)
		}
		if sums[pos] != want {
			return nil, fmt.Errorf("recovered shard checksum mismatch at position %d", pos)
		}
	}
	for _, out := range outs {
		if out == nil {
			continue
		}
		if err := out.Commit(); err != nil {
			return nil, fmt.Errorf("rename recovered temp: %w", err)
		}
	}
	return sums, nil
}
