//go:build integration

package db_test

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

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
			if err := db.Migrate(context.Background(), d, db.ShopSchema); err != nil {
				t.Errorf("migrate: %v", err)
			}
		})
	}
	wg.Wait()
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	files, err := fs.Glob(db.ShopSchema, "migrations/*.sql")
	if err != nil || n != len(files) {
		t.Fatalf("applied migrations = %d, want each of the %d files once (%v)", n, len(files), err)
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

// Under overload it is kinder to say "busy" at once than to let everyone wait and then say it.
func TestTooManyWaitersAreTurnedAwayAtOnce(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	conns := int(d.Pool.Config().MaxConns)
	for range conns {
		c, err := d.Pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Release()
	}
	const extra = 50
	results := make(chan time.Duration, 16*conns+extra)
	for range cap(results) {
		go func() {
			start := time.Now()
			if err := d.WithConn(ctx, func(db.Querier) error { return nil }); !errors.Is(err, db.ErrBusy) {
				t.Errorf("err = %v, want ErrBusy", err)
			}
			results <- time.Since(start)
		}()
	}
	quick := 0
	for range cap(results) {
		if <-results < time.Second {
			quick++
		}
	}
	if quick != extra {
		t.Errorf("%d were turned away at once, want %d", quick, extra)
	}
}

// Right after a reset the statistics say that orders is empty, and it must still be read by its index.
func TestLookupsUseTheIndexOnAnEmptyTable(t *testing.T) {
	d, ctx := testdb.New(t), context.Background()
	if _, err := d.Pool.Exec(ctx, `ANALYZE orders`); err != nil {
		t.Fatal(err)
	}
	rows, err := d.Pool.Query(ctx, `EXPLAIN UPDATE orders SET unit_id = 1 WHERE id = '00000000-0000-0000-0000-000000000000'`)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(plan, "\n"), "Seq Scan") {
		t.Errorf("the plan scans the whole table:\n%s", strings.Join(plan, "\n"))
	}
}
