// Package shardio provides shared chunked I/O for large shard data-plane
// operations. It deliberately stays below the EC codec: it owns buffers,
// streaming reads/writes, hashing, and atomic output publication.
package shardio

import (
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ddy2006/packfs/internal/checksum"
)

// DefaultChunkSize is the conservative chunk size for 100 GB-class shards.
const DefaultChunkSize = 8 << 20

// Mode selects the implementation used by shardio operations.
type Mode string

const (
	// ModeStream is the chunked, buffer-reusing implementation.
	ModeStream Mode = "stream"
	// ModeLegacy preserves the previous whole-segment implementation.
	ModeLegacy Mode = "legacy"
)

// ResolveMode resolves an explicit value, then PACKFS_SHARDIO_MODE, then
// defaults to stream.
func ResolveMode(v string) (Mode, error) {
	if v == "" {
		v = os.Getenv("PACKFS_SHARDIO_MODE")
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "stream":
		return ModeStream, nil
	case "legacy":
		return ModeLegacy, nil
	default:
		return "", fmt.Errorf("invalid io mode %q (want stream or legacy)", v)
	}
}

// IsLegacy reports whether the legacy implementation was selected.
func (m Mode) IsLegacy() bool { return m == ModeLegacy }

// NormalizeChunkSize returns a usable chunk size.
func NormalizeChunkSize(n int) int {
	if n <= 0 {
		return DefaultChunkSize
	}
	return n
}

// BufferPool reuses fixed-size chunk buffers.
type BufferPool struct {
	size int
	pool sync.Pool
}

// NewBufferPool creates a pool of chunk-sized buffers.
func NewBufferPool(size int) *BufferPool {
	size = NormalizeChunkSize(size)
	p := &BufferPool{size: size}
	p.pool.New = func() any { return make([]byte, size) }
	return p
}

// ChunkSize returns the fixed buffer size.
func (p *BufferPool) ChunkSize() int { return p.size }

// Get returns a chunk-sized buffer.
func (p *BufferPool) Get() []byte {
	return p.pool.Get().([]byte)[:p.size]
}

// Put returns a buffer to the pool. Buffers smaller than the pool size are
// discarded to keep every pooled buffer fixed-size.
func (p *BufferPool) Put(b []byte) {
	if cap(b) < p.size {
		return
	}
	p.pool.Put(b[:p.size])
}

// HashWriter hashes bytes as they are written.
type HashWriter struct {
	w      io.Writer
	h      hash.Hash
	n      int64
	serial bool
}

// NewHashWriter wraps w with BLAKE3-256 accounting. The hasher may use
// multiple cores internally when a Write is large enough.
func NewHashWriter(w io.Writer) *HashWriter {
	return newHashWriter(w, false)
}

// NewHashWriterSerialHash wraps w with BLAKE3-256 accounting but feeds the
// hasher in small blocks so it does not start its own worker pool. Use this
// when multiple shard writers already hash concurrently.
func NewHashWriterSerialHash(w io.Writer) *HashWriter {
	return newHashWriter(w, true)
}

func newHashWriter(w io.Writer, serial bool) *HashWriter {
	return &HashWriter{w: w, h: checksum.New(), serial: serial}
}

// Write writes p and updates the BLAKE3-256 state.
func (w *HashWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if n > 0 {
		hashed := p[:n]
		if w.serial {
			// BLAKE3 only starts parallel workers for writes larger than
			// several 16 KiB buffers. Feed it 64 KiB blocks instead.
			const blockSize = 64 << 10
			for len(hashed) > 0 {
				block := hashed
				if len(block) > blockSize {
					block = block[:blockSize]
				}
				_, _ = w.h.Write(block)
				hashed = hashed[len(block):]
			}
		} else {
			_, _ = w.h.Write(hashed)
		}
		w.n += int64(n)
	}
	return n, err
}

// Sum returns the lowercase hex BLAKE3-256 of bytes written so far.
func (w *HashWriter) Sum() string { return fmt.Sprintf("%x", w.h.Sum(nil)) }

// N returns the number of bytes written.
func (w *HashWriter) N() int64 { return w.n }

// AtomicWriter writes to path.tmp, hashes the bytes, syncs and optionally
// renames to path. Abort removes the temporary file.
type AtomicWriter struct {
	f         *os.File
	tmp       string
	path      string
	hw        *HashWriter
	closed    bool
	committed bool
}

// NewAtomicWriter creates path.tmp and its parent directory.
func NewAtomicWriter(path string, perm os.FileMode) (*AtomicWriter, error) {
	return newAtomicWriter(path, perm, false)
}

// NewAtomicWriterSerialHash is like NewAtomicWriter but avoids BLAKE3's
// internal worker pool, for use when callers already write multiple outputs
// concurrently.
func NewAtomicWriterSerialHash(path string, perm os.FileMode) (*AtomicWriter, error) {
	return newAtomicWriter(path, perm, true)
}

func newAtomicWriter(path string, perm os.FileMode, serialHash bool) (*AtomicWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return nil, err
	}
	hw := NewHashWriter(f)
	if serialHash {
		hw = NewHashWriterSerialHash(f)
	}
	return &AtomicWriter{f: f, tmp: tmp, path: path, hw: hw}, nil
}

// Write writes p to the temporary file and updates the hash.
func (w *AtomicWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("atomic writer closed: %s", w.tmp)
	}
	return w.hw.Write(p)
}

// Hash returns the BLAKE3-256 of bytes written so far.
func (w *AtomicWriter) Hash() string { return w.hw.Sum() }

// N returns the number of bytes written.
func (w *AtomicWriter) N() int64 { return w.hw.N() }

// Path returns the final output path.
func (w *AtomicWriter) Path() string { return w.path }

// TmpPath returns the temporary output path.
func (w *AtomicWriter) TmpPath() string { return w.tmp }

// SyncClose flushes and closes the temporary file.
func (w *AtomicWriter) SyncClose() error {
	if w.closed {
		return nil
	}
	w.closed = true
	if err := w.f.Sync(); err != nil {
		_ = w.f.Close()
		return err
	}
	return w.f.Close()
}

// Commit syncs, closes and renames the temporary file to the final path.
func (w *AtomicWriter) Commit() error {
	if w.committed {
		return nil
	}
	if err := w.SyncClose(); err != nil {
		return err
	}
	if err := os.Rename(w.tmp, w.path); err != nil {
		return err
	}
	w.committed = true
	return nil
}

// Abort closes and removes the temporary file. It is safe to call after
// Commit.
func (w *AtomicWriter) Abort() {
	if w.committed {
		return
	}
	if !w.closed {
		_ = w.f.Close()
		w.closed = true
	}
	_ = os.Remove(w.tmp)
}

// CopyRange copies [offset, offset+size) from f to dst using buf. size <= 0
// means from offset to EOF. It returns the number of bytes copied.
func CopyRange(dst io.Writer, f *os.File, offset, size int64, buf []byte) (int64, error) {
	if offset < 0 || size < 0 {
		return 0, fmt.Errorf("invalid range offset=%d size=%d", offset, size)
	}
	if len(buf) == 0 {
		return 0, fmt.Errorf("empty copy buffer")
	}
	end := offset + size
	if size <= 0 {
		info, err := f.Stat()
		if err != nil {
			return 0, err
		}
		end = info.Size()
	}
	if end < offset {
		return 0, fmt.Errorf("invalid range offset=%d end=%d", offset, end)
	}

	var total int64
	for off := offset; off < end; {
		n := int64(len(buf))
		if end-off < n {
			n = end - off
		}
		nr, err := f.ReadAt(buf[:n], off)
		if nr > 0 {
			if werr := writeFull(dst, buf[:nr]); werr != nil {
				return total, werr
			}
			total += int64(nr)
			off += int64(nr)
		}
		if err != nil {
			if err == io.EOF && off == end {
				break
			}
			return total, err
		}
		if int64(nr) != n {
			return total, io.ErrUnexpectedEOF
		}
	}
	return total, nil
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if n > 0 {
			p = p[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// HashFile streams a file through BLAKE3-256 and returns its hash and size.
func HashFile(path string, chunkSize int) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()

	pool := NewBufferPool(chunkSize)
	buf := pool.Get()
	defer pool.Put(buf)

	h := checksum.New()
	n, err := CopyRange(h, f, 0, 0, buf)
	if err != nil {
		return "", n, err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), n, nil
}
