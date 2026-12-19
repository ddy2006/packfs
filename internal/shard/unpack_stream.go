package shard

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/shardio"
)

// UnpackOptions controls the unpack implementation.
type UnpackOptions struct {
	IOMode    string // stream / legacy
	ChunkSize int
}

// UnpackShardFile unpacks one shard with the default stream implementation.
func UnpackShardFile(ctx context.Context, store UnpackStore, shardID int,
	shardAbsPath, targetRoot, compress, format string) (int, error) {
	return UnpackShardFileWithOptions(ctx, store, shardID, shardAbsPath,
		targetRoot, compress, format, UnpackOptions{})
}

// UnpackShardFileWithOptions unpacks one shard. Tar/iso always use the legacy
// implementation; bin uses stream unless legacy was selected.
func UnpackShardFileWithOptions(ctx context.Context, store UnpackStore, shardID int,
	shardAbsPath, targetRoot, compress, format string, opts UnpackOptions) (int, error) {
	if format == "" {
		format = "bin"
	}
	if err := ValidateFormat(format); err != nil {
		return 0, err
	}
	if err := ValidateCompress(compress); err != nil {
		return 0, err
	}
	mode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return 0, err
	}
	if format != "bin" || mode.IsLegacy() {
		return unpackShardFileLegacy(ctx, store, shardID, shardAbsPath,
			targetRoot, compress, format)
	}
	return unpackShardFileStream(ctx, store, shardID, shardAbsPath,
		targetRoot, compress, opts.ChunkSize)
}

// UnpackDataset extracts all files of one dataset with the default stream
// implementation.
func UnpackDataset(ctx context.Context, store DatasetUnpackStore, datasetID int,
	shardRoot, targetRoot, compress, format string) (int, error) {
	return UnpackDatasetWithOptions(ctx, store, datasetID, shardRoot, targetRoot,
		compress, format, UnpackOptions{})
}

// UnpackDatasetWithOptions extracts all files of one dataset.
func UnpackDatasetWithOptions(ctx context.Context, store DatasetUnpackStore, datasetID int,
	shardRoot, targetRoot, compress, format string, opts UnpackOptions) (int, error) {
	return unpackDatasetWithResolver(ctx, store, datasetID,
		func(sh *Shard) string { return filepath.Join(shardRoot, sh.FilePath) },
		targetRoot, compress, format, opts)
}

// UnpackDatasetWithResolvedPaths extracts all files of one dataset using
// resolved shard paths where available, falling back to shardRoot+logical path.
func UnpackDatasetWithResolvedPaths(ctx context.Context, store DatasetUnpackStore,
	datasetID int, shardRoot string, shardPaths map[string]string,
	targetRoot, compress, format string, opts UnpackOptions) (int, error) {
	return unpackDatasetWithResolver(ctx, store, datasetID,
		func(sh *Shard) string {
			if p := shardPaths[sh.FilePath]; p != "" {
				return p
			}
			return filepath.Join(shardRoot, sh.FilePath)
		}, targetRoot, compress, format, opts)
}

func unpackDatasetWithResolver(ctx context.Context, store DatasetUnpackStore, datasetID int,
	shardPath func(*Shard) string, targetRoot, compress, format string, opts UnpackOptions) (int, error) {
	if format == "" {
		format = "bin"
	}
	if err := ValidateFormat(format); err != nil {
		return 0, err
	}
	if err := ValidateCompress(compress); err != nil {
		return 0, err
	}
	mode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return 0, err
	}
	if format != "bin" || mode.IsLegacy() {
		return unpackDatasetLegacy(ctx, store, datasetID, shardPath, targetRoot,
			compress, format)
	}
	return unpackDatasetStream(ctx, store, datasetID, shardPath, targetRoot,
		compress, opts.ChunkSize)
}

func unpackShardFileStream(ctx context.Context, store UnpackStore, shardID int,
	shardAbsPath, targetRoot, compress string, chunkSize int) (int, error) {
	infos, err := store.ListUnpackInfo(ctx, shardID)
	if err != nil {
		return 0, err
	}
	src, cleanup, err := openUnpackSource(shardAbsPath, compress, targetRoot)
	if err != nil {
		return 0, err
	}
	defer cleanup()

	pool := shardio.NewBufferPool(chunkSize)
	buf := pool.Get()
	defer pool.Put(buf)
	isShardCompress, isSegmentCompress, isXZ := unpackCompressMode(compress)

	for _, info := range infos {
		outPath, err := safeJoin(targetRoot, info.FilePath)
		if err != nil {
			return 0, err
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
			return 0, err
		}
		out, err := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
		if err != nil {
			return 0, fmt.Errorf("create output file %s: %w", outPath, err)
		}
		err = copyUnpackSegment(out, src, info, isShardCompress, isSegmentCompress, isXZ, buf)
		closeErr := out.Close()
		if err != nil {
			return 0, err
		}
		if closeErr != nil {
			return 0, closeErr
		}
	}
	return len(infos), nil
}

func unpackDatasetStream(ctx context.Context, store DatasetUnpackStore, datasetID int,
	shardPath func(*Shard) string, targetRoot, compress string, chunkSize int) (int, error) {
	shards, err := store.FindByDataset(ctx, datasetID)
	if err != nil {
		return 0, fmt.Errorf("list dataset shards: %w", err)
	}

	shardInfos := make(map[int][]UnpackInfo, len(shards))
	hasFileOffset := map[string]bool{}
	for _, sh := range shards {
		infos, err := store.ListUnpackInfo(ctx, sh.ID)
		if err != nil {
			return 0, fmt.Errorf("list unpack info for shard %d: %w", sh.ID, err)
		}
		shardInfos[sh.ID] = infos
		for _, info := range infos {
			if info.FileOffset > 0 {
				hasFileOffset[info.FilePath] = true
			}
		}
	}

	isShardCompress, isSegmentCompress, isXZ := unpackCompressMode(compress)
	pool := shardio.NewBufferPool(chunkSize)
	buf := pool.Get()
	defer pool.Put(buf)

	created := map[string]bool{}
	createdCount := 0
	for _, sh := range shards {
		src, cleanup, err := openUnpackSource(shardPath(sh),
			compress, targetRoot)
		if err != nil {
			return createdCount, fmt.Errorf("open shard %s: %w", sh.FilePath, err)
		}
		for _, info := range shardInfos[sh.ID] {
			outPath, err := safeJoin(targetRoot, info.FilePath)
			if err != nil {
				cleanup()
				return createdCount, err
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
				cleanup()
				return createdCount, err
			}

			flags := os.O_WRONLY
			if !created[info.FilePath] {
				flags |= os.O_CREATE | os.O_TRUNC
			}
			out, err := os.OpenFile(outPath, flags, 0644)
			if err != nil {
				cleanup()
				return createdCount, fmt.Errorf("open output file %s: %w", outPath, err)
			}

			var dst io.Writer = out
			if hasFileOffset[info.FilePath] {
				dst = io.NewOffsetWriter(out, info.FileOffset)
			} else if _, err := out.Seek(0, io.SeekEnd); err != nil {
				_ = out.Close()
				cleanup()
				return createdCount, err
			}

			err = copyUnpackSegment(dst, src, info, isShardCompress, isSegmentCompress, isXZ, buf)
			closeErr := out.Close()
			if err != nil {
				cleanup()
				return createdCount, err
			}
			if closeErr != nil {
				cleanup()
				return createdCount, closeErr
			}
			if !created[info.FilePath] {
				createdCount++
				created[info.FilePath] = true
			}
		}
		cleanup()
	}
	return createdCount, nil
}

func unpackCompressMode(compress string) (isShard, isSegment, isXZ bool) {
	switch compress {
	case "zstd", "xz":
		isShard = true
	case "segment:zstd", "segment:xz":
		isSegment = true
	}
	isXZ = compress == "xz" || compress == "segment:xz"
	return
}

// openUnpackSource opens a shard. For shard-level compression it decompresses
// to a temporary file in targetRoot, because compressed shards have no random
// access. The caller must call cleanup.
func openUnpackSource(path, compress, targetRoot string) (*os.File, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	isShardCompress, _, isXZ := unpackCompressMode(compress)
	if !isShardCompress {
		return f, func() { _ = f.Close() }, nil
	}
	if err := os.MkdirAll(targetRoot, 0755); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(targetRoot, ".packfs-unpack-*")
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}

	dec, err := shardio.NewDecompressor(f, isXZ)
	if err != nil {
		cleanup()
		_ = f.Close()
		return nil, nil, err
	}
	pool := shardio.NewBufferPool(0)
	buf := pool.Get()
	_, copyErr := io.CopyBuffer(tmp, dec, buf)
	pool.Put(buf)
	closeErr := dec.Close()
	_ = f.Close()
	if copyErr != nil {
		cleanup()
		return nil, nil, copyErr
	}
	if closeErr != nil {
		cleanup()
		return nil, nil, closeErr
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, nil, err
	}
	return tmp, cleanup, nil
}

func copyUnpackSegment(dst io.Writer, src *os.File, info UnpackInfo,
	isShardCompress, isSegmentCompress, isXZ bool, buf []byte) error {
	if info.Offset < 0 || info.Size < 0 || info.Csize < 0 {
		return fmt.Errorf("invalid segment range offset=%d size=%d csize=%d",
			info.Offset, info.Size, info.Csize)
	}

	var r io.Reader
	var closer io.Closer
	switch {
	case isShardCompress:
		r = io.NewSectionReader(src, info.Offset, info.Size)
	case isSegmentCompress:
		size := info.Size
		if info.Csize > 0 {
			size = info.Csize
		}
		dec, err := shardio.NewDecompressor(io.NewSectionReader(src, info.Offset, size), isXZ)
		if err != nil {
			return fmt.Errorf("decompress segment: %w", err)
		}
		r = dec
		closer = dec
	default:
		r = io.NewSectionReader(src, info.Offset, info.Size)
	}

	n, err := io.CopyBuffer(dst, r, buf)
	if closer != nil {
		if closeErr := closer.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return fmt.Errorf("read segment: %w", err)
	}
	if n != info.Size {
		return fmt.Errorf("segment size mismatch: got %d want %d", n, info.Size)
	}
	return nil
}
