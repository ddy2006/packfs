package ec

import (
	"fmt"
	"os"
	"runtime"

	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/klauspost/reedsolomon"
)

// PositionedFile is a StreamFile at a stripe position. DATA positions are
// 0..k-1; EC positions are k..k+m-1.
type PositionedFile struct {
	Pos  int
	File StreamFile
}

// ReconstructStripeStreamingHashedSelected rebuilds outputs from an explicit
// survivor set. It opens only survivors and writes only outputs, so callers can
// pass exactly k survivors instead of every available shard. The output checksum is
// checked against expected before any output is published.
func ReconstructStripeStreamingHashedSelected(survivors, outputs []PositionedFile,
	k, m int, paddedSize int64, chunkSize int, expected map[int]string) (map[int]string, error) {
	if k <= 0 || m <= 0 {
		return nil, fmt.Errorf("k and m must be positive")
	}
	if err := ValidateChunkSize(chunkSize); err != nil {
		return nil, err
	}
	total := k + m
	if len(survivors) < k {
		return nil, fmt.Errorf("need at least %d survivors, got %d", k, len(survivors))
	}
	if len(survivors) > total {
		return nil, fmt.Errorf("too many survivors: %d (k+m=%d)", len(survivors), total)
	}

	survivorSet := make(map[int]bool, len(survivors))
	for _, s := range survivors {
		if s.Pos < 0 || s.Pos >= total {
			return nil, fmt.Errorf("survivor position %d out of range 0..%d", s.Pos, total-1)
		}
		if s.File.Path == "" {
			return nil, fmt.Errorf("survivor position %d has empty path", s.Pos)
		}
		if survivorSet[s.Pos] {
			return nil, fmt.Errorf("duplicate survivor position %d", s.Pos)
		}
		survivorSet[s.Pos] = true
	}

	outputSet := make(map[int]bool, len(outputs))
	for _, o := range outputs {
		if o.Pos < 0 || o.Pos >= total {
			return nil, fmt.Errorf("output position %d out of range 0..%d", o.Pos, total-1)
		}
		if o.File.Path == "" {
			return nil, fmt.Errorf("output position %d has empty path", o.Pos)
		}
		if survivorSet[o.Pos] {
			return nil, fmt.Errorf("output position %d is also a survivor", o.Pos)
		}
		if outputSet[o.Pos] {
			return nil, fmt.Errorf("duplicate output position %d", o.Pos)
		}
		outputSet[o.Pos] = true
	}
	if len(outputs) == 0 {
		for pos, want := range expected {
			if want != "" {
				return nil, fmt.Errorf("no recovered output for expected position %d", pos)
			}
		}
		return map[int]string{}, nil
	}

	open := make([]*os.File, total)
	defer func() {
		for _, f := range open {
			if f != nil {
				_ = f.Close()
			}
		}
	}()
	for _, s := range survivors {
		f, err := os.Open(s.File.Path)
		if err != nil {
			return nil, fmt.Errorf("open survivor position %d %q: %w", s.Pos, s.File.Path, err)
		}
		open[s.Pos] = f
	}

	enc, err := reedsolomon.New(k, m)
	if err != nil {
		return nil, fmt.Errorf("create RS encoder: %w", err)
	}

	outs := make(map[int]*shardio.AtomicWriter, len(outputs))
	defer func() {
		for _, out := range outs {
			out.Abort()
		}
	}()
	for _, o := range outputs {
		out, err := shardio.NewAtomicWriter(o.File.Path, 0644)
		if err != nil {
			return nil, fmt.Errorf("create recovery temp for position %d: %w", o.Pos, err)
		}
		outs[o.Pos] = out
	}

	required := make([]bool, total)
	for _, o := range outputs {
		required[o.Pos] = true
	}
	if runtime.GOMAXPROCS(0) > 1 && len(survivors) > 1 {
		if err := reconstructSelectedParallel(enc, survivors, outputs, open, outs, required,
			k, paddedSize, chunkSize); err != nil {
			return nil, err
		}
	} else {
		if err := reconstructSelectedSerial(enc, survivors, outputs, open, outs, required,
			k, paddedSize, chunkSize); err != nil {
			return nil, err
		}
	}

	sums := make(map[int]string, len(outputs))
	for _, o := range outputs {
		out := outs[o.Pos]
		if err := out.SyncClose(); err != nil {
			return nil, fmt.Errorf("sync recovered position %d: %w", o.Pos, err)
		}
		sums[o.Pos] = out.Hash()
	}
	for pos, want := range expected {
		if want == "" {
			continue
		}
		got, ok := sums[pos]
		if !ok {
			return nil, fmt.Errorf("no recovered output for expected position %d", pos)
		}
		if got != want {
			return nil, fmt.Errorf("recovered shard checksum mismatch at position %d", pos)
		}
	}
	for _, o := range outputs {
		if err := outs[o.Pos].Commit(); err != nil {
			return nil, fmt.Errorf("rename recovered position %d: %w", o.Pos, err)
		}
	}
	return sums, nil
}
