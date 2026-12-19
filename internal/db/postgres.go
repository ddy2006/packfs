package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed postgres_migrations/*.sql
var postgresMigrationsFS embed.FS

type postgresMigration struct {
	version int
	name    string
	sql     string
}

func loadPostgresMigrations() ([]postgresMigration, error) {
	names, err := fs.Glob(postgresMigrationsFS, "postgres_migrations/*.sql")
	if err != nil {
		return nil, fmt.Errorf("list postgres migrations: %w", err)
	}
	migrations := make([]postgresMigration, 0, len(names))
	for _, name := range names {
		base := path.Base(name)
		i := strings.IndexByte(base, '_')
		if i <= 0 {
			return nil, fmt.Errorf("invalid postgres migration name %q", base)
		}
		version, err := strconv.Atoi(base[:i])
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("invalid postgres migration version in %q", base)
		}
		data, err := postgresMigrationsFS.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read postgres migration %s: %w", base, err)
		}
		migrations = append(migrations, postgresMigration{
			version: version,
			name:    base,
			sql:     string(data),
		})
	}
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].version < migrations[j].version
	})
	for i := 1; i < len(migrations); i++ {
		if migrations[i].version == migrations[i-1].version {
			return nil, fmt.Errorf("duplicate postgres migration version %d", migrations[i].version)
		}
	}
	return migrations, nil
}

// PostgresDSN returns PACKFS_PG_URL or an error when it is unset.
func PostgresDSN() (string, error) {
	dsn := os.Getenv("PACKFS_PG_URL")
	if dsn == "" {
		return "", fmt.Errorf("PACKFS_PG_URL is not set")
	}
	return dsn, nil
}

// OpenPostgres opens a pgx pool from PACKFS_PG_URL.
func OpenPostgres(ctx context.Context) (*pgxpool.Pool, error) {
	dsn, err := PostgresDSN()
	if err != nil {
		return nil, err
	}
	return OpenPostgresDSN(ctx, dsn)
}

// OpenOptionalPostgres returns nil when PACKFS_PG_URL is not configured. A
// configured but unreachable PostgreSQL returns an error so callers do not
// silently skip summary registration.
func OpenOptionalPostgres(ctx context.Context) (*pgxpool.Pool, error) {
	dsn := os.Getenv("PACKFS_PG_URL")
	if dsn == "" {
		return nil, nil
	}
	return OpenPostgresDSN(ctx, dsn)
}

// OpenPostgresDSN opens a pgx pool from an explicit DSN.
func OpenPostgresDSN(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return pool, nil
}

const createSchemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version BIGINT PRIMARY KEY,
  name TEXT NOT NULL,
  applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`

// InitPostgresSchema applies pending global schema migrations.
func InitPostgresSchema(ctx context.Context, pool *pgxpool.Pool) error {
	migrations, err := loadPostgresMigrations()
	if err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, createSchemaMigrationsSQL); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	rows, err := pool.Query(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("read schema_migrations: %w", err)
	}
	applied := make(map[int]bool)
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return fmt.Errorf("scan schema_migrations: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate schema_migrations: %w", err)
	}
	rows.Close()

	for _, m := range migrations {
		if applied[m.version] {
			continue
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin postgres migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("apply postgres migration %s: %w", m.name, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO schema_migrations (version, name) VALUES ($1, $2)`,
			m.version, m.name); err != nil {
			tx.Rollback(ctx)
			return fmt.Errorf("record postgres migration %s: %w", m.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit postgres migration %s: %w", m.name, err)
		}
	}
	return nil
}

// PostgresSchemaVersion returns the highest applied migration version.
func PostgresSchemaVersion(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var version int
	if err := pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&version); err != nil {
		return 0, fmt.Errorf("read postgres schema version: %w", err)
	}
	return version, nil
}
