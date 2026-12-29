//go:build integration

package outbox_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"dropday/internal/db"
	"dropday/internal/outbox"
	"dropday/internal/testdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ctx = context.Background()

func write(t *testing.T, d *db.DB, n int, topic string) {
	t.Helper()
	if err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		for i := range n {
			if err := outbox.Write(ctx, tx, topic, map[string]int{"n": i}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, d *db.DB, where string) (n int) {
	t.Helper()
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE `+where).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func makeDue(t *testing.T, d *db.DB) {
	t.Helper()
	if _, err := d.Pool.Exec(ctx, `UPDATE outbox SET next_attempt_at = now() WHERE processed_at IS NULL`); err != nil {
		t.Fatal(err)
	}
}

type receiver struct {
	mu   sync.Mutex
	seen map[uuid.UUID]int
	err  error
}

func (r *receiver) send(_ context.Context, m outbox.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[uuid.UUID]int{}
	}
	r.seen[m.EventID]++
	return r.err
}

func TestRelaysShareTheWork(t *testing.T) {
	d, r := testdb.New(t), &receiver{}
	write(t, d, 250, outbox.OrderPaid)
	relay := outbox.Relay(d, map[string]outbox.Sender{outbox.OrderPaid: r.send})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := relay(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for id, n := range r.seen {
		if n != 1 {
			t.Errorf("message %s was sent %d times", id, n)
		}
	}
	if len(r.seen) != 250 || count(t, d, `processed_at IS NULL`) != 0 {
		t.Errorf("%d messages were sent, want 250", len(r.seen))
	}
}

func TestFailedMessageIsSentAgainLater(t *testing.T) {
	d, r := testdb.New(t), &receiver{err: errors.New("down")}
	write(t, d, 1, outbox.OrderPaid)
	relay := outbox.Relay(d, map[string]outbox.Sender{outbox.OrderPaid: r.send})
	run := func(want int) {
		t.Helper()
		if n, err := relay(ctx); n != want || err != nil {
			t.Fatalf("relayed %d, %v; want %d", n, err, want)
		}
	}
	run(0)
	run(0) // not due yet
	if len(r.seen) != 1 || count(t, d, `attempts = 1 AND next_attempt_at BETWEEN now() + interval '1 second' AND now() + interval '3 seconds'`) != 1 {
		t.Errorf("want one attempt, and the next one in about two seconds")
	}
	makeDue(t, d)
	r.err = nil
	run(1)
	for _, n := range r.seen {
		if n != 2 {
			t.Errorf("sent %d times, want 2 with the same event id", n)
		}
	}
}

// A worker that dies after claiming a message must not take the message with it.
func TestMessageOfADeadWorkerIsSentAgain(t *testing.T) {
	d, r := testdb.New(t), &receiver{}
	write(t, d, 1, outbox.OrderPaid)
	dying, die := context.WithCancel(ctx)
	_, _ = outbox.Relay(d, map[string]outbox.Sender{outbox.OrderPaid: func(context.Context, outbox.Message) error {
		die()
		return nil
	}})(dying)
	if count(t, d, `processed_at IS NULL AND next_attempt_at > now()`) != 1 {
		t.Fatal("want the message unprocessed and still reserved for the dead worker")
	}
	makeDue(t, d)
	if n, err := outbox.Relay(d, map[string]outbox.Sender{outbox.OrderPaid: r.send})(ctx); n != 1 || err != nil {
		t.Fatalf("relayed %d, %v", n, err)
	}
}

func TestNothingIsSentAfterARollback(t *testing.T) {
	d := testdb.New(t)
	stop := errors.New("stop")
	if err := d.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		return errors.Join(outbox.Write(ctx, tx, outbox.OrderPaid, 1), stop)
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if count(t, d, `true`) != 0 {
		t.Error("the message survived the rollback")
	}
}
