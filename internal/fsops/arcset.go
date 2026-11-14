package fsops

import (
	"context"
	"fmt"
	"path/filepath"

	pfuse "github.com/ddy2006/packfs/internal/fuse"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ArcsetMount is a prepared read-only arcset mount.
type ArcsetMount struct {
	ArcsetID int64
	Index    *pfuse.Index
	FsName   string
}

// OpenArcset prepares an arcset mount. PostgreSQL is required; dataset DB
// paths can be overridden with datasetDBDir.
func OpenArcset(ctx context.Context, pool *pgxpool.Pool, arcsetID int64, datasetDBDir string) (*ArcsetMount, error) {
	if datasetDBDir != "" {
		abs, err := filepath.Abs(datasetDBDir)
		if err != nil {
			return nil, fmt.Errorf("resolve dataset db dir: %w", err)
		}
		datasetDBDir = abs
	}
	idx, err := pfuse.BuildArcsetIndex(ctx, pool, pfuse.ArcsetMountOptions{
		ArcsetID:     arcsetID,
		DatasetDBDir: datasetDBDir,
	})
	if err != nil {
		return nil, err
	}
	return &ArcsetMount{
		ArcsetID: arcsetID,
		Index:    idx,
		FsName:   fmt.Sprintf("packfs:arcset:%d", arcsetID),
	}, nil
}
