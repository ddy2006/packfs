package shard

import (
	"io"

	"github.com/ddy2006/packfs/internal/shardio"
)

// NewCompressor creates a compressor writer for the given algorithm.
// isXZ=true uses XZ, otherwise uses zstd.
func NewCompressor(w io.Writer, isXZ bool) (io.WriteCloser, error) {
	return shardio.NewCompressor(w, isXZ)
}

// CompressBytes compresses data using the given algorithm.
func CompressBytes(data []byte, isXZ bool) ([]byte, error) {
	return shardio.CompressBytes(data, isXZ)
}

// parseCompressMode splits compress config into component flags.
func parseCompressMode(compress string) (isSegment, isShard, isXZ bool) {
	return shardio.ParseCompressMode(compress)
}
