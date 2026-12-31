//go:build integration

package payments_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dropday/internal/api"
	"dropday/internal/audit"
	"dropday/internal/auth"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/history"
	"dropday/internal/inventory"
	"dropday/internal/jobs"
	"dropday/internal/mailsink"
	"dropday/internal/outbox"
	"dropday/internal/payfake"
	"dropday/internal/payments"
	"dropday/internal/sales"
	"dropday/internal/testdb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ctx        = context.Background()
	authKey    = []byte("auth")
	webhookKey = []byte("hook")
)

// lab is the whole system in one process: the shop, the provider and the mail service. Nothing in it
// runs on its own. A test decides when each background job gets its turn, and how fast time passes.
type lab struct {
	t        testing.TB
	shop     *db.DB
	ledger   *db.DB
	api      *api.Server
	url      string
	pay      *payments.Service
	provider *payfake.Server
	payURL   string
	mail     *mailsink.Server
	relay    func(context.Context) (int, error)
	sweep    jobs.Job
	sale     string
	keys     int
	told     bytes.Buffer // what buyers were told, as the simulator would write it down
}

func newLab(t testing.TB, seed uint64) *lab {
	t.Helper()
	redis := os.Getenv("DD_TEST_REDIS")
	if redis == "" {
		t.Fatal("DD_TEST_REDIS is not set; run the tests with `task test:integration`")
	}
	l := &lab{t: t, shop: testdb.New(t), ledger: testdb.With(t, payfake.Schema)}
	serve := func(h http.Handler) string {
		s := httptest.NewServer(h)
		t.Cleanup(s.Close)
		return s.URL
	}
	// The shop and the provider each need the other's address, so the shop's handler is filled in last.
	var shop http.Handler
	l.url = serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { shop.ServeHTTP(w, r) }))
	l.provider = payfake.New(payfake.Config{DB: l.ledger, WebhookURL: l.url + "/webhooks/payments", WebhookKey: webhookKey, Seed: seed})
	l.mail = mailsink.New(l.ledger)
	l.payURL = serve(l.provider.API())
	l.pay = &payments.Service{DB: l.shop, Provider: payments.NewClient(l.payURL)}
	rdb := hints.NewRedis(redis, hints.WritePatience)
	t.Cleanup(func() { _ = rdb.Close() })
	l.api = api.New(api.Config{DB: l.shop, Hints: hints.NewReader(rdb), AuthKey: authKey, Payments: l.pay, WebhookKey: webhookKey})
	shop = l.api.Public()
	l.relay = outbox.Relay(l.shop, l.pay.Senders(serve(l.mail.API())))
	l.sweep = jobs.ExpireHolds(l.shop, inventory.Options{})
	l.faults(nil)
	return l
}

// wipe empties both databases, which is much quicker than making new ones.
func (l *lab) wipe() {
	l.t.Helper()
	// Not TRUNCATE, which makes new files for every table and index.
	l.exec(l.shop, `DELETE FROM payments; DELETE FROM refunds; DELETE FROM webhook_events; DELETE FROM idempotency_keys; DELETE FROM outbox;
		DELETE FROM orders; DELETE FROM units; DELETE FROM stock; DELETE FROM sales`)
	l.exec(l.ledger, `DELETE FROM refunds; DELETE FROM intents; DELETE FROM pending_webhooks; DELETE FROM messages`)
}

// faults starts from a provider that decides at once and accepts every card.
func (l *lab) faults(change func(*payfake.Settings)) {
	l.t.Helper()
	var s payfake.Settings
	if change != nil {
		change(&s)
	}
	if err := l.provider.Set(s); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) open(units int, strategy string) {
	l.t.Helper()
	l.sale = "p-" + uuid.NewString()[:8]
	l.told.Reset()
	if err := l.shop.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		return sales.Create(ctx, tx, sales.New{ID: l.sale, Name: "Test", TotalUnits: units, PriceCents: 500, Strategy: strategy,
			PerUserLimit: 1, ReservationTTL: time.Minute, PaymentWindow: 20 * time.Second})
	}); err != nil {
		l.t.Fatal(err)
	}
}

type reply struct {
	code     int
	replayed bool
	OrderID  string `json:"order_id"`
	UnitID   int    `json:"unit_id"`
	Status   string `json:"status"`
	Error    string `json:"error"`
}

func (r reply) String() string { return strings.TrimSpace(fmt.Sprint(r.code, " ", r.Status, r.Error)) }

// busyTries is how often a request is sent again when the shop is too busy, as it asks its clients to do.
// The tests share one database, so on a loaded machine that is a normal answer.
const busyTries = 50

func (l *lab) call(user, method, path, key string) reply {
	l.t.Helper()
	r := l.callOnce(user, method, path, key)
	for n := 0; n < busyTries && r.code == http.StatusServiceUnavailable && r.Error == "busy"; n++ {
		time.Sleep(200 * time.Millisecond)
		r = l.callOnce(user, method, path, key)
	}
	return r
}

// patiently does the same for calls that do not go through the API.
func patiently(do func() error) error {
	err := do()
	for n := 0; n < busyTries && errors.Is(err, db.ErrBusy); n++ {
		time.Sleep(200 * time.Millisecond)
		err = do()
	}
	return err
}

func (l *lab) callOnce(user, method, path, key string) reply {
	l.t.Helper()
	req, err := http.NewRequest(method, l.url+path, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+auth.Mint(authKey, user))
	req.Header.Set("Idempotency-Key", key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Error(err)
		return reply{}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	r := reply{code: resp.StatusCode, replayed: resp.Header.Get("Idempotent-Replayed") == "true"}
	if err := json.Unmarshal(raw, &r); err != nil {
		l.t.Errorf("%s %s: %s", method, path, raw)
	}
	return r
}

func (l *lab) key() string { l.keys++; return fmt.Sprint("k", l.keys) }

func (l *lab) note(user, op, outcome, order string, unit int) {
	e := history.Event{User: user, Op: op, Outcome: outcome, OrderID: order, UnitID: unit}
	l.told.Write(e.AppendJSON(nil))
}

func (l *lab) reserve(user string) reply {
	l.t.Helper()
	r := l.call(user, "POST", "/sales/"+l.sale+"/reserve", l.key())
	if r.OrderID != "" {
		l.note(user, history.OpReserve, history.Reserved, r.OrderID, r.UnitID)
	}
	return r
}

// checkout also waits until the shop has spoken to the provider, or has failed to.
func (l *lab) checkout(user, order, key string) reply {
	l.t.Helper()
	r := l.call(user, "POST", "/orders/"+order+"/checkout", key)
	l.api.Wait()
	if r.code/100 == 2 {
		l.note(user, history.OpCheckout, r.Status, order, 0)
	}
	return r
}

func (l *lab) cancel(user, order string) reply {
	l.t.Helper()
	r := l.call(user, "DELETE", "/orders/"+order, "")
	if r.code == 200 {
		l.note(user, history.OpCancel, history.Cancelled, order, 0)
	}
	return r
}

// buy takes a buyer up to the point where the provider has to decide.
func (l *lab) buy(user string) string {
	l.t.Helper()
	r := l.reserve(user)
	if r.code != 201 {
		l.t.Fatalf("reserve: %s", r)
	}
	if c := l.checkout(user, r.OrderID, l.key()); c.String() != "202 payment_pending" {
		l.t.Fatalf("checkout: %s", c)
	}
	return r.OrderID
}

func (l *lab) round(name string, job func(context.Context) (int, error)) int {
	l.t.Helper()
	n, err := job(ctx)
	if err != nil {
		l.t.Fatalf("%s: %v", name, err)
	}
	return n
}

func (l *lab) finalize()  { l.t.Helper(); l.round("finalize", l.provider.Finalize) }
func (l *lab) deliver()   { l.t.Helper(); l.round("deliver", l.provider.Deliver) }
func (l *lab) reconcile() { l.t.Helper(); l.round("reconcile", l.pay.Reconcile) }

func (l *lab) exec(d *db.DB, sql string, args ...any) {
	l.t.Helper()
	if _, err := d.Pool.Exec(ctx, sql, args...); err != nil {
		l.t.Fatalf("%s: %v", sql, err)
	}
}

// pass lets time go by, by moving every stored time into the past.
func (l *lab) pass(d time.Duration) {
	l.t.Helper()
	earlier := func(sql string) string {
		return strings.ReplaceAll(sql, "AGO", fmt.Sprintf("interval '%d ms'", d.Milliseconds()))
	}
	l.exec(l.shop, earlier(`
		UPDATE orders SET reserved_until = reserved_until - AGO, payment_deadline = payment_deadline - AGO WHERE status IN ('reserved', 'payment_pending');
		UPDATE payments SET created_at = created_at - AGO, next_check_at = next_check_at - AGO WHERE status IN ('creating', 'processing', 'unknown');
		UPDATE refunds SET next_check_at = next_check_at - AGO WHERE status = 'requested';
		UPDATE outbox SET next_attempt_at = next_attempt_at - AGO WHERE processed_at IS NULL`))
	l.exec(l.ledger, earlier(`
		UPDATE intents SET finalize_at = finalize_at - AGO WHERE status = 'processing';
		UPDATE refunds SET finalize_at = finalize_at - AGO WHERE status = 'processing';
		UPDATE pending_webhooks SET deliver_at = deliver_at - AGO WHERE delivered_at IS NULL AND NOT dropped`))
}

func (l *lab) value(d *db.DB, sql string, args ...any) string {
	l.t.Helper()
	var v *string
	if err := d.Pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
		l.t.Fatalf("%s: %v", sql, err)
	}
	if v == nil {
		return "null"
	}
	return *v
}

func (l *lab) status(order string) string {
	l.t.Helper()
	return l.value(l.shop, `SELECT status FROM orders WHERE id = $1`, order)
}

func (l *lab) expectStatus(order, want string) {
	l.t.Helper()
	if got := l.status(order); got != want {
		l.t.Fatalf("order is %s, want %s", got, want)
	}
}

// settle lifts all faults and gives every job its turn until nothing is left to do.
func (l *lab) settle() error {
	l.faults(nil)
	l.mail.Set(mailsink.Faults{})
	for range 40 {
		for _, job := range []func(context.Context) (int, error){
			l.sweep, l.provider.Finalize, l.provider.Deliver, l.pay.Reconcile, l.relay, l.pay.ReconcileRefunds,
		} {
			if _, err := job(ctx); err != nil {
				return err
			}
		}
		open := l.value(l.shop, `SELECT ((SELECT count(*) FROM orders WHERE status IN ('reserved', 'payment_pending', 'refund_pending'))
			+ (SELECT count(*) FROM payments WHERE status IN ('creating', 'processing', 'unknown'))
			+ (SELECT count(*) FROM outbox WHERE processed_at IS NULL))::text`)
		webhooks := l.value(l.ledger, `SELECT count(*)::text FROM pending_webhooks WHERE delivered_at IS NULL AND NOT dropped`)
		if open == "0" && webhooks == "0" {
			return nil
		}
		l.pass(70 * time.Second)
	}
	return fmt.Errorf("the sale did not settle")
}

func (l *lab) final() (audit.Report, error) {
	return audit.Final(ctx, audit.Sources{Shop: l.shop, Ledger: l.ledger, History: bytes.NewReader(l.told.Bytes())}, l.sale)
}

// finish settles the sale and fails the test if any invariant is broken.
func (l *lab) finish() audit.Report {
	l.t.Helper()
	if err := l.settle(); err != nil {
		l.t.Fatal(err)
	}
	r, err := l.final()
	if err != nil {
		l.t.Fatal(err)
	}
	if len(r.Checked) != 7 || len(r.Violations) != 0 {
		l.t.Fatalf("checked %v, violations %+v", r.Checked, r.Violations)
	}
	return r
}
