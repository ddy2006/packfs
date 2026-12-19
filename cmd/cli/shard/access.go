package shard

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/ddy2006/packfs/internal/datasetreg"
	"github.com/jackc/pgx/v5/pgxpool"
)

func touchDatasetAccess(ctx context.Context, pool *pgxpool.Pool, sqlitePath string) {
	if pool == nil {
		return
	}
	if _, err := datasetreg.TouchAccessForSQLite(ctx, pool, sqlitePath, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "warning: update dataset last_access_at: %v\n", err)
	}
}

func touchDatasetRefsAccess(ctx context.Context, pool *pgxpool.Pool, refs []int64) {
	if pool == nil || len(refs) == 0 {
		return
	}
	if _, err := datasetreg.TouchAccessRefs(ctx, pool, refs, time.Now()); err != nil {
		fmt.Fprintf(os.Stderr, "warning: update dataset last_access_at: %v\n", err)
	}
}
