package ec

import (
	"fmt"
	"hash"
	"io"
	"os"

	"github.com/ddy2006/packfs/internal/checksum"
	"github.com/klauspost/reedsolomon"
)

// VerifyStripeStreamingHashed verifies a complete stripe chunk by chunk and
// returns the BLAKE3-256 checksum of each DATA shard's actual bytes. The DATA bytes are
// hashed during the same read used by RS verification, so callers do not need
// a separate full-file checksum pass. Padding bytes beyond a DATA shard's Size are
// not included in its hash.
func VerifyStripeStreamingHashed(files []StreamFile, k, m int, paddedSize int64,
	chunkSize int) (map[int]string, bool, error) {
	if len(files) != k+m {
		return nil, false, fmt.Errorf("expected %d files, got %d", k+m, len(files))
	}
	if err := ValidateChunkSize(chunkSize); err != nil {
		return nil, false, err
	}
	if m <= 0 {
		return nil, false, fmt.Errorf("m must be positive for EC verification")
	}

	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return nil, false, fmt.Errorf("create RS encoder: %w", err)
	}

	open := make([]*os.File, k+m)
	defer func() {
		for _, f := range open {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	for i, sf := range files {
		f, err := os.Open(sf.Path)
		if err != nil {
			return nil, false, fmt.Errorf("open shard %q: %w", sf.Path, err)
		}
		open[i] = f
	}

	hashers := make([]hash.Hash, k)
	for i := 0; i < k; i++ {
		if files[i].Type == 'D' {
			hashers[i] = checksum.New()
		}
	}

	bufs := make([][]byte, k+m)
	verified := true
	for off := int64(0); off < paddedSize; off += int64(chunkSize) {
		n := int64(chunkSize)
		if paddedSize-off < n {
			n = paddedSize - off
		}
		for i := 0; i < k+m; i++ {
			buf := make([]byte, int(n))
			if _, err := open[i].ReadAt(buf, off); err != nil && err != io.EOF {
				return nil, false, fmt.Errorf("read shard %q: %w", files[i].Path, err)
			}
			bufs[i] = buf

			if i >= k || hashers[i] == nil {
				continue
			}
			want := n
			if files[i].Size <= 0 {
				want = 0
			} else if off >= files[i].Size {
				want = 0
			} else if off+want > files[i].Size {
				want = files[i].Size - off
			}
			if want > 0 {
				if _, err := hashers[i].Write(buf[:want]); err != nil {
					return nil, false, fmt.Errorf("hash DATA shard %q: %w", files[i].Path, err)
				}
			}
		}
		ok, err := enc.Verify(bufs)
		if err != nil {
			return nil, false, fmt.Errorf("verify chunk at %d: %w", off, err)
		}
		if !ok {
			verified = false
		}
	}

	sums := make(map[int]string, k)
	for i, h := range hashers {
		if h != nil {
			sums[i] = fmt.Sprintf("%x", h.Sum(nil))
		}
	}
	return sums, verified, nil
}
