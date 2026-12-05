// Package copyops copies shard files between POSIX-visible roots.
package copyops

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/ddy2006/packfs/internal/location"
	"github.com/ddy2006/packfs/internal/shardio"
)

// Options controls one shard copy/move batch.
type Options struct {
	Shards    []location.ShardPath
	ToKind    string
	ToNode    string
	ToRoot    string
	FromKind  string
	FromNode  string
	FromRoot  string
	Move      bool
	IOMode    string
	ChunkSize int
}

// Result describes one copied shard.
type Result struct {
	LogicalPath string
	SourcePath  string
	TargetPath  string
	TargetKind  string
	TargetNode  string
	TargetRoot  string
	FileSize    int64
	SHA256      string
}

// Copy copies or moves each shard to ToRoot/<logical_path>.
func Copy(ctx context.Context, opts Options) ([]Result, error) {
	if opts.ToRoot == "" {
		return nil, fmt.Errorf("target root is required")
	}
	toRoot, err := filepath.Abs(opts.ToRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve target root: %w", err)
	}
	if opts.ToKind == "" {
		opts.ToKind = "global"
	}
	mode, err := shardio.ResolveMode(opts.IOMode)
	if err != nil {
		return nil, err
	}
	var out []Result
	for _, sh := range opts.Shards {
		src, err := selectSource(sh, opts)
		if err != nil {
			return out, err
		}
		targetRel := sh.LogicalPath
		targetPath := filepath.Join(toRoot, targetRel)
		var sum string
		if mode.IsLegacy() {
			sum, err = copyVerified(src.Path, targetPath, sh.SHA256)
		} else {
			sum, err = copyVerifiedStream(src.Path, targetPath, sh.SHA256, opts.ChunkSize)
		}
		if err != nil {
			return out, fmt.Errorf("copy %s: %w", sh.LogicalPath, err)
		}
		if opts.Move {
			if err := os.Remove(src.Path); err != nil {
				return out, fmt.Errorf("remove source %s: %w", src.Path, err)
			}
		}
		info, _ := os.Stat(targetPath)
		var size int64
		if info != nil {
			size = info.Size()
		}
		out = append(out, Result{
			LogicalPath: sh.LogicalPath, SourcePath: src.Path, TargetPath: targetPath,
			TargetKind: opts.ToKind, TargetNode: opts.ToNode, TargetRoot: toRoot,
			FileSize: size, SHA256: sum,
		})
	}
	return out, nil
}

func selectSource(sh location.ShardPath, opts Options) (location.ReplicaPath, error) {
	for _, r := range sh.Replicas {
		if !r.Available {
			continue
		}
		if opts.FromKind != "" && r.Kind != opts.FromKind {
			continue
		}
		if opts.FromNode != "" && r.NodeIP != opts.FromNode {
			continue
		}
		if opts.FromRoot != "" && r.Root != opts.FromRoot {
			continue
		}
		return r, nil
	}
	return location.ReplicaPath{}, fmt.Errorf("shard %s has no matching available replica", sh.LogicalPath)
}

func copyVerified(src, dst, checksum string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		os.Remove(tmp)
		return "", err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return "", err
	}
	sum := fmt.Sprintf("%x", h.Sum(nil))
	if checksum != "" && sum != checksum {
		os.Remove(tmp)
		return "", fmt.Errorf("checksum mismatch: got %s want %s", sum, checksum)
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		return "", err
	}
	return sum, nil
}

func copyVerifiedStream(src, dst, checksum string, chunkSize int) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()

	out, err := shardio.NewAtomicWriter(dst, 0644)
	if err != nil {
		return "", err
	}
	defer out.Abort()

	pool := shardio.NewBufferPool(chunkSize)
	buf := pool.Get()
	defer pool.Put(buf)

	if _, err := shardio.CopyRange(out, in, 0, 0, buf); err != nil {
		return "", err
	}
	if err := out.SyncClose(); err != nil {
		return "", err
	}
	sum := out.Hash()
	if checksum != "" && sum != checksum {
		return "", fmt.Errorf("checksum mismatch: got %s want %s", sum, checksum)
	}
	if err := out.Commit(); err != nil {
		return "", err
	}
	return sum, nil
}
