package fuse

import (
	"io"
	"os"
	"path/filepath"
)

const readFileChunkSize = 4 << 20

// ReadFile streams one indexed file to w in file order. It returns the number
// of uncompressed bytes written and touches dataset access accounting after a
// successful read.
func (idx *Index) ReadFile(w io.Writer, filePath string) (int64, error) {
	if idx == nil {
		return 0, os.ErrNotExist
	}
	clean := filepath.Clean(filePath)
	if err := ValidateVirtualPath(clean); err != nil {
		return 0, err
	}
	segs, ok := idx.Files[clean]
	if !ok {
		segs, ok = idx.Files[filePath]
		if !ok {
			return 0, os.ErrNotExist
		}
	}

	buf := make([]byte, readFileChunkSize)
	var written int64
	for _, seg := range segs {
		if seg.ShardPath == "" {
			return written, os.ErrNotExist
		}
		for off := int64(0); off < seg.Size; {
			n := int64(len(buf))
			if off+n > seg.Size {
				n = seg.Size - off
			}
			data, err := readSegment(seg, off, n, idx.Compress)
			if err != nil {
				return written, err
			}
			if len(data) == 0 {
				break
			}
			if _, err := w.Write(data); err != nil {
				return written, err
			}
			written += int64(len(data))
			off += int64(len(data))
		}
	}
	for _, seg := range segs {
		idx.touchAccess(seg.DatasetUID)
	}
	return written, nil
}
