//go:build integration

package db_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"dropday/internal/db"
	"dropday/internal/testdb"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestMigrateIsSafeToRunTogetherAndAgain(t *testing.T) {
	d := testdb.New(t)
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if err := db.Migrate(context.Background(), d); err != nil {
				t.Errorf("migrate: %v", err)
			}
		})
	}
	wg.Wait()
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("applied migrations = %d, want 1", n)
	}
}

func TestWithTxRetriesDeadlocksAndThenGivesUp(t *testing.T) {
	d := testdb.New(t)
	calls := 0
	err := d.WithTx(context.Background(), pgx.ReadCommitted, func(pgx.Tx) error {
		calls++
		if calls < 3 {
			return &pgconn.PgError{Code: "40P01"}
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("calls = %d, err = %v; want 3 calls and success", calls, err)
	}

	calls = 0
	err = d.WithTx(context.Background(), pgx.ReadCommitted, func(pgx.Tx) error {
		calls++
		return &pgconn.PgError{Code: "40001"}
	})
	if err == nil || calls != 4 {
		t.Fatalf("calls = %d, err = %v; want 4 calls and an error", calls, err)
	}
}

func TestWithTxDoesNotRetryBusinessErrors(t *testing.T) {
	d := testdb.New(t)
	want := errors.New("no")
	calls := 0
	err := d.WithTx(context.Background(), pgx.ReadCommitted, func(pgx.Tx) error { calls++; return want })
	if !errors.Is(err, want) || calls != 1 {
		t.Fatalf("calls = %d, err = %v", calls, err)
	}
}

func TestExhaustedPoolIsBusy(t *testing.T) {
	d := testdb.New(t)
	for range d.Pool.Config().MaxConns {
		c, err := d.Pool.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
	}
	err := d.WithTx(context.Background(), pgx.ReadCommitted, func(pgx.Tx) error { return nil })
	if !errors.Is(err, db.ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
}
