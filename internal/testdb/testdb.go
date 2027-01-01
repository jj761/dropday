//go:build integration

// Package testdb gives every integration test its own freshly migrated database.
package testdb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"testing"

	"dropday/internal/db"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const templateLock = 7_310_002

// New returns an empty shop database that is dropped when the test ends.
func New(t testing.TB) *db.DB {
	t.Helper()
	return With(t, db.ShopSchema)
}

// With does the same for any schema. It clones a migrated template, which is much faster than migrating.
func With(t testing.TB, schema fs.FS) *db.DB {
	t.Helper()
	ctx := context.Background()
	base := os.Getenv("DD_TEST_PG")
	if base == "" {
		t.Fatal("DD_TEST_PG is not set; run the tests with `task test:integration`")
	}
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatalf("connect to test Postgres (is `task up` running?): %v", err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })

	template, err := ensureTemplate(ctx, admin, base, schema)
	if err != nil {
		t.Fatalf("prepare template database: %v", err)
	}
	name := "t_" + hex.EncodeToString(uuidBytes())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+template); err != nil {
		t.Fatalf("clone template: %v", err)
	}
	// Waiting for the disk at every commit only protects against a power cut, which no test simulates.
	if _, err := admin.Exec(ctx, "ALTER DATABASE "+name+" SET synchronous_commit = off"); err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(ctx, withDatabase(base, name), 25)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Close()
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop test database: %v", err)
		}
	})
	return d
}

func uuidBytes() []byte {
	id := uuid.New()
	return id[:]
}

// ensureTemplate creates the template once per schema version. The hash in the name means a changed
// migration gets a new template. The lock is needed because test packages run in parallel processes.
func ensureTemplate(ctx context.Context, admin *pgx.Conn, base string, schema fs.FS) (string, error) {
	files, err := schemaFiles(schema)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(files)
	name := "dd_template_" + hex.EncodeToString(sum[:6])

	if _, err := admin.Exec(ctx, `SELECT pg_advisory_lock($1)`, templateLock); err != nil {
		return "", err
	}
	defer func() { _, _ = admin.Exec(ctx, `SELECT pg_advisory_unlock($1)`, templateLock) }()

	var exists bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname=$1)`, name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return "", err
	}
	if err := migrate(ctx, withDatabase(base, name), schema); err != nil {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		return "", fmt.Errorf("migrate template: %w", err)
	}
	return name, nil
}

func migrate(ctx context.Context, dsn string, schema fs.FS) error {
	d, err := db.Open(ctx, dsn, 2)
	if err != nil {
		return err
	}
	defer d.Close() // a template cannot be cloned while someone is connected to it
	return db.Migrate(ctx, d, schema)
}

func withDatabase(dsn, name string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	u.Path = "/" + name
	return u.String()
}

// schemaFiles returns the contents of the migrations, which tell whether the schema has changed.
func schemaFiles(schema fs.FS) ([]byte, error) {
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
