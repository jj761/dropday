package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ShopSchema holds the shop's migrations.
var ShopSchema fs.FS = migrations

// migrationLock is an arbitrary number that identifies our advisory lock.
const migrationLock = 7_310_001

// Migrate applies every migration in schema that has not been applied yet. Replicas that start
// together take turns through an advisory lock, so each file runs exactly once.
func Migrate(ctx context.Context, d *DB, schema fs.FS) error {
	files, err := fs.Glob(schema, "migrations/*.sql") // sorted by name
	if err != nil {
		return err
	}
	return d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrationLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		for _, name := range files {
			if err := applyOnce(ctx, tx, schema, name); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}
		}
		return nil
	})
}

func applyOnce(ctx context.Context, tx pgx.Tx, schema fs.FS, name string) error {
	tag, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1) ON CONFLICT DO NOTHING`, name)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	sql, err := fs.ReadFile(schema, name)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, string(sql))
	return err
}

// MigrateWhenReady keeps trying, because Postgres may still be starting.
func MigrateWhenReady(ctx context.Context, d *DB, schema fs.FS) error {
	for {
		err := Migrate(ctx, d, schema)
		if err == nil {
			return nil
		}
		slog.Warn("database is not ready, trying again", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// SchemaFiles returns the migration contents, so tests can tell when the schema changes.
func SchemaFiles(schema fs.FS) ([]byte, error) {
	files, err := fs.Glob(schema, "migrations/*.sql")
	if err != nil {
		return nil, err
	}
	var all []byte
	for _, name := range files {
		sql, err := fs.ReadFile(schema, name)
		if err != nil {
			return nil, err
		}
		all = append(all, sql...)
	}
	return all, nil
}
