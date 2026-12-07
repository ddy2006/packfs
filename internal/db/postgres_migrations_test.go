package db_test

import (
	"context"
	"testing"

	"github.com/ddy2006/packfs/internal/db"
	"github.com/ddy2006/packfs/internal/pgtest"
)

func TestInitPostgresSchemaMigrations(t *testing.T) {
	pool := pgtest.Open(t)
	ctx := context.Background()

	version, err := db.PostgresSchemaVersion(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if version != 1 {
		t.Fatalf("schema version = %d, want 1", version)
	}

	if err := db.InitPostgresSchema(ctx, pool); err != nil {
		t.Fatalf("re-run migrations: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("schema_migrations rows = %d, want 1", count)
	}
}
