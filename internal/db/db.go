// Package db holds the Postgres connection pool, the transaction helper and the migrations.
package db

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	acquireTimeout = 2 * time.Second
	waitersPerConn = 16 // beyond this many, a request would probably wait in vain
	maxTxAttempts  = 4  // the first try plus three retries
)

// ErrBusy means no database connection became free in time, too many requests were already waiting, or
// the database is out of reach. The caller should ask the client to retry.
var ErrBusy = errors.New("database is busy")

var txRetries = promauto.NewCounter(prometheus.CounterOpts{
	Name: "dd_db_tx_retries_total",
	Help: "Transactions run again after a transient database error.",
})

// Querier is what a pool, a connection and a transaction have in common.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// DB is a connection pool that gives up quickly when it is exhausted.
type DB struct {
	Pool    *pgxpool.Pool
	waiting chan struct{} // holds one entry for each request that is waiting for a connection
}

// Open creates a pool. It does not wait for the database to be reachable.
func Open(ctx context.Context, dsn string, maxConns int32) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database address: %w", err)
	}
	cfg.MaxConns = maxConns
	// Every hot query finds its rows by an index. A sale starts with an empty orders table, and until
	// Postgres next gathers statistics it would believe that scanning the table is cheaper, which
	// gets slower with every order.
	cfg.ConnConfig.RuntimeParams["enable_seqscan"] = "off"
	// That setting makes a scan that cannot be avoided look enormous, and Postgres would then spend far
	// longer compiling the query than running it.
	cfg.ConnConfig.RuntimeParams["jit"] = "off"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	return &DB{Pool: pool, waiting: make(chan struct{}, waitersPerConn*int(maxConns))}, nil
}

// Close closes every connection.
func (d *DB) Close() { d.Pool.Close() }

// WithConn runs fn on one pooled connection, or returns ErrBusy if none is free in time.
func (d *DB) WithConn(ctx context.Context, fn func(Querier) error) error {
	conn, err := d.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return fn(conn)
}

// WithTx runs fn in a transaction: it commits when fn returns nil and rolls back otherwise.
//
// Transient errors run fn again. That includes a connection lost during COMMIT, when we cannot know
// whether the commit happened. So fn must be safe to run twice: it has to look at the current state
// (an idempotency record, an order's status) before changing anything.
func (d *DB) WithTx(ctx context.Context, iso pgx.TxIsoLevel, fn func(pgx.Tx) error) error {
	var err error
	for attempt := 1; attempt <= maxTxAttempts; attempt++ {
		if attempt > 1 {
			txRetries.Inc()
		}
		err = d.runTx(ctx, iso, fn)
		if err == nil || !isTransient(err) || ctx.Err() != nil {
			return err
		}
	}
	return err
}

func (d *DB) runTx(ctx context.Context, iso pgx.TxIsoLevel, fn func(pgx.Tx) error) error {
	conn, err := d.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: iso}, fn)
}

func (d *DB) acquire(ctx context.Context) (*pgxpool.Conn, error) {
	select {
	case d.waiting <- struct{}{}:
		defer func() { <-d.waiting }()
	default:
		return nil, ErrBusy
	}
	actx, cancel := context.WithTimeout(ctx, acquireTimeout)
	defer cancel()
	conn, err := d.Pool.Acquire(actx)
	if err != nil {
		// Our own timeout means "busy"; the caller's deadline or cancellation is theirs to handle.
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, ErrBusy
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("acquire connection: %w", err)
		}
		// The database is restarting or out of reach. Trying again later is all that anyone can do.
		return nil, fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return conn, nil
}

func isTransient(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "40001", "40P01", // serialization failure, deadlock
			"57P01", "57P02", "57P03": // the server is stopping, has crashed, or is starting
			return true
		}
		return false
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

// IsUniqueViolation reports whether err is a duplicate key on the named constraint or index.
func IsUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
