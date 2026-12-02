// Package recoverec reconstructs missing DATA/EC shards from a stripe.
package recoverec

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

type stripeMeta struct {
	k, m           int
	partitionWidth int
	seqWidth       int
	layout         string
	format         string
	compress       string
}

func parseMeta(m map[string]any) (stripeMeta, error) {
	parts := strings.SplitN(metaString(m, "ec"), "+", 2)
	if len(parts) != 2 {
		return stripeMeta{}, fmt.Errorf("invalid ec metadata")
	}
	k, err := strconv.Atoi(parts[0])
	if err != nil {
		return stripeMeta{}, fmt.Errorf("invalid ec k")
	}
	mcount, err := strconv.Atoi(parts[1])
	if err != nil {
		return stripeMeta{}, fmt.Errorf("invalid ec m")
	}
	out := stripeMeta{
		k:              k,
		m:              mcount,
		partitionWidth: metaInt(m, "partition_width"),
		seqWidth:       metaInt(m, "seq_width"),
		layout:         metaString(m, "layout"),
		format:         metaString(m, "format"),
		compress:       metaString(m, "compress"),
	}
	if out.partitionWidth == 0 {
		out.partitionWidth = 2
	}
	if out.seqWidth == 0 {
		out.seqWidth = 3
	}
	if out.layout == "" {
		out.layout = "raid3"
	}
	if out.format == "" {
		out.format = "bin"
	}
	return out, nil
}

func normalizePath(root, p string) string {
	if p == "" {
		return p
	}
	if filepath.IsAbs(p) {
		if rel, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
		return filepath.ToSlash(p)
	}
	return filepath.ToSlash(filepath.Clean(p))
}

func metaString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func metaInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func metaInt64(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	}
	return 0
}
