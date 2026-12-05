package shardio

import (
	"bytes"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

// NewCompressor creates a compressor writer for the given algorithm.
// isXZ=true uses XZ, otherwise uses zstd.
func NewCompressor(w io.Writer, isXZ bool) (io.WriteCloser, error) {
	if isXZ {
		return xz.NewWriter(w)
	}
	return zstd.NewWriter(w)
}

type readCloser struct {
	io.Reader
	close func() error
}

func (r *readCloser) Close() error { return r.close() }

// NewDecompressor creates a streaming decompressor reader.
func NewDecompressor(r io.Reader, isXZ bool) (io.ReadCloser, error) {
	if isXZ {
		zr, err := xz.NewReader(r)
		if err != nil {
			return nil, err
		}
		return &readCloser{Reader: zr, close: func() error { return nil }}, nil
	}
	zr, err := zstd.NewReader(r)
	if err != nil {
		return nil, err
	}
	return &readCloser{Reader: zr, close: func() error { zr.Close(); return nil }}, nil
}

// CompressBytes compresses data using the given algorithm.
func CompressBytes(data []byte, isXZ bool) ([]byte, error) {
	var buf bytes.Buffer
	w, err := NewCompressor(&buf, isXZ)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ValidateCompress checks a supported compression mode.
func ValidateCompress(compress string) error {
	switch compress {
	case "", "zstd", "xz", "segment:zstd", "segment:xz":
		return nil
	default:
		return fmt.Errorf("unsupported compress mode %q", compress)
	}
}

// ParseCompressMode splits compress config into component flags.
func ParseCompressMode(compress string) (isSegment, isShard, isXZ bool) {
	switch compress {
	case "segment:zstd", "segment:xz":
		isSegment = true
	case "zstd", "xz":
		isShard = true
	}
	isXZ = compress == "xz" || compress == "segment:xz"
	return
}
