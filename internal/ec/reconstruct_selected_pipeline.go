package ec

import (
	"context"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/ddy2006/packfs/internal/shardio"
	"github.com/klauspost/reedsolomon"
)

type selectedChunk struct {
	off int64
	n   int
	buf []byte
}

func reconstructSelectedSerial(enc reedsolomon.Encoder, survivors, outputs []PositionedFile,
	open []*os.File, outs map[int]*shardio.AtomicWriter, required []bool,
	k int, paddedSize int64, chunkSize int) error {
	total := len(open)
	survivorSet := make(map[int]bool, len(survivors))
	for _, s := range survivors {
		survivorSet[s.Pos] = true
	}

	pool := shardio.NewBufferPool(chunkSize)
	bufs := make([][]byte, total)
	for _, s := range survivors {
		bufs[s.Pos] = pool.Get()
	}
	defer func() {
		for _, b := range bufs {
			if b != nil {
				pool.Put(b)
			}
		}
	}()

	for off := int64(0); off < paddedSize; off += int64(chunkSize) {
		n := int64(chunkSize)
		if paddedSize-off < n {
			n = paddedSize - off
		}
		for pos := range bufs {
			if !survivorSet[pos] {
				bufs[pos] = nil
			}
		}
		for _, s := range survivors {
			buf := bufs[s.Pos][:n]
			clear(buf)
			want := n
			if s.Pos < k && s.File.Size > 0 && off+want > s.File.Size {
				want = s.File.Size - off
				if want < 0 {
					want = 0
				}
			}
			if s.File.Type == 'P' {
				want = 0
			}
			if want > 0 {
				if _, err := open[s.Pos].ReadAt(buf[:want], off); err != nil && err != io.EOF {
					return fmt.Errorf("read survivor position %d %q: %w", s.Pos, s.File.Path, err)
				}
			}
			bufs[s.Pos] = buf
		}

		if err := enc.ReconstructSome(bufs, required); err != nil {
			return fmt.Errorf("reconstruct chunk at %d: %w", off, err)
		}

		for _, o := range outputs {
			buf := bufs[o.Pos]
			if buf == nil {
				return fmt.Errorf("reconstruct produced no data at position %d", o.Pos)
			}
			writeN := int64(len(buf))
			if o.Pos < k && off+writeN > o.File.Size {
				writeN = o.File.Size - off
				if writeN < 0 {
					writeN = 0
				}
			}
			if o.File.Type == 'P' {
				writeN = 0
			}
			if _, err := outs[o.Pos].Write(buf[:writeN]); err != nil {
				return fmt.Errorf("write recovered position %d: %w", o.Pos, err)
			}
		}
	}
	return nil
}

func reconstructSelectedParallel(enc reedsolomon.Encoder, survivors, outputs []PositionedFile,
	open []*os.File, outs map[int]*shardio.AtomicWriter, required []bool,
	k int, paddedSize int64, chunkSize int) error {
	nWorkers := len(survivors)
	ready := make([]chan selectedChunk, nWorkers)
	ret := make([]chan struct{}, nWorkers)
	for i := 0; i < nWorkers; i++ {
		ready[i] = make(chan selectedChunk, 1)
		ret[i] = make(chan struct{}, 1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errCh := make(chan error, nWorkers)
	report := func(err error) {
		select {
		case errCh <- err:
		default:
		}
	}

	pool := shardio.NewBufferPool(chunkSize)
	var wg sync.WaitGroup
	for i, s := range survivors {
		wg.Add(1)
		go func(i int, s PositionedFile) {
			defer wg.Done()
			buf := pool.Get()
			defer pool.Put(buf)
			for off := int64(0); off < paddedSize; off += int64(chunkSize) {
				n := int64(chunkSize)
				if paddedSize-off < n {
					n = paddedSize - off
				}
				b := buf[:n]
				clear(b)
				want := n
				if s.Pos < k && s.File.Size > 0 && off+want > s.File.Size {
					want = s.File.Size - off
					if want < 0 {
						want = 0
					}
				}
				if s.File.Type == 'P' {
					want = 0
				}
				if want > 0 {
					if _, err := open[s.Pos].ReadAt(b[:want], off); err != nil && err != io.EOF {
						report(fmt.Errorf("read survivor position %d %q: %w", s.Pos, s.File.Path, err))
						return
					}
				}
				select {
				case ready[i] <- selectedChunk{off: off, n: int(n), buf: b}:
				case <-ctx.Done():
					return
				}
				select {
				case <-ret[i]:
				case <-ctx.Done():
					return
				}
			}
		}(i, s)
	}

	survivorSet := make(map[int]bool, len(survivors))
	for _, s := range survivors {
		survivorSet[s.Pos] = true
	}
	bufs := make([][]byte, len(open))
	chunks := make([]selectedChunk, nWorkers)
	numChunks := int64(0)
	if paddedSize > 0 {
		numChunks = (paddedSize + int64(chunkSize) - 1) / int64(chunkSize)
	}

	for c := int64(0); c < numChunks; c++ {
		off := c * int64(chunkSize)
		for i := range survivors {
			select {
			case ch := <-ready[i]:
				if ch.off != off {
					cancel()
					wg.Wait()
					return fmt.Errorf("survivor %d chunk offset %d, want %d", survivors[i].Pos, ch.off, off)
				}
				chunks[i] = ch
			case err := <-errCh:
				cancel()
				wg.Wait()
				return err
			case <-ctx.Done():
				wg.Wait()
				return ctx.Err()
			}
		}
		for pos := range bufs {
			if !survivorSet[pos] {
				bufs[pos] = nil
			}
		}
		for i, s := range survivors {
			bufs[s.Pos] = chunks[i].buf
		}
		if err := enc.ReconstructSome(bufs, required); err != nil {
			cancel()
			wg.Wait()
			return fmt.Errorf("reconstruct chunk at %d: %w", off, err)
		}
		for _, s := range survivors {
			bufs[s.Pos] = nil
		}
		// Release read buffers before writing the output, so readers can
		// prefetch the next chunk while the writer and checksum run.
		for i := 0; i < nWorkers; i++ {
			ret[i] <- struct{}{}
		}
		for _, o := range outputs {
			buf := bufs[o.Pos]
			if buf == nil {
				cancel()
				wg.Wait()
				return fmt.Errorf("reconstruct produced no data at position %d", o.Pos)
			}
			writeN := int64(len(buf))
			if o.Pos < k && off+writeN > o.File.Size {
				writeN = o.File.Size - off
				if writeN < 0 {
					writeN = 0
				}
			}
			if o.File.Type == 'P' {
				writeN = 0
			}
			if _, err := outs[o.Pos].Write(buf[:writeN]); err != nil {
				cancel()
				wg.Wait()
				return fmt.Errorf("write recovered position %d: %w", o.Pos, err)
			}
		}
	}

	wg.Wait()
	select {
	case err := <-errCh:
		return err
	default:
	}
	return nil
}
