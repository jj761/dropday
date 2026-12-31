//go:build integration

package payments_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dropday/internal/audit"
	"dropday/internal/inventory"
	"dropday/internal/payfake"
	"dropday/internal/payments"
	"dropday/internal/sales"
	"dropday/internal/signature"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestPaidOrder(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	order := l.buy("anna")
	l.finalize()
	l.deliver()
	l.expectStatus(order, "paid")
	if r := l.checkout("anna", order, l.key()); r.String() != "200 paid" {
		t.Errorf("checkout of a paid order: %s", r)
	}
	if r := l.reserve("ben"); r.Error != "sold_out" {
		t.Errorf("the only unit is sold, but reserve says %s", r)
	}
	if r := l.finish(); r.Units["sold"] != 1 || r.Orders["paid"] != 1 {
		t.Errorf("report = %+v", r)
	}
}

func TestCheckoutAnswers(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(3, sales.UnitRows)
	expect := func(what string, r reply, want string, replayed bool) {
		t.Helper()
		if r.String() != want || r.replayed != replayed {
			t.Errorf("%s: %s (replayed %t), want %s (%t)", what, r, r.replayed, want, replayed)
		}
	}
	order := l.reserve("anna").OrderID
	expect("not the buyer's order", l.checkout("ben", order, "x"), "403 not_your_order", false)
	expect("unknown order", l.checkout("anna", uuid.NewString(), "x"), "404 order_not_found", false)
	expect("no key", l.checkout("anna", order, ""), "400 idempotency_key_required", false)
	expect("first", l.checkout("anna", order, "a"), "202 payment_pending", false)
	expect("same key", l.checkout("anna", order, "a"), "202 payment_pending", true)
	expect("other key", l.checkout("anna", order, "b"), "200 payment_pending", false)
	expect("cancel while paying", l.cancel("anna", order), "409 payment_pendinginvalid_state", false)

	late := l.reserve("ben").OrderID
	l.exec(l.shop, `UPDATE orders SET reserved_until = now() WHERE id = $1`, late)
	expect("hold ran out", l.checkout("ben", late, "c"), "410 expired", false)
	l.expectStatus(late, "expired")
	expect("hold ran out, again", l.checkout("ben", late, "c"), "410 expired", false)

	gone := l.reserve("cleo").OrderID
	l.cancel("cleo", gone)
	expect("cancelled", l.checkout("cleo", gone, "d"), "409 cancelledinvalid_state", false)
	if n := l.value(l.ledger, `SELECT count(*)::text FROM intents`); n != "1" {
		t.Errorf("%s payments at the provider, want 1", n)
	}
	l.finish()
}

func TestCheckoutSentManyTimesAtOnceChargesOnce(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	order := l.reserve("anna").OrderID
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		seen = map[string]int{}
	)
	for i := range 40 {
		wg.Go(func() {
			r := l.call("anna", "POST", "/orders/"+order+"/checkout", fmt.Sprint("same-", i%2))
			mu.Lock()
			defer mu.Unlock()
			seen[fmt.Sprint(r, " ", r.replayed)]++
		})
	}
	wg.Wait()
	l.api.Wait()
	if seen["202 payment_pending false"] != 1 || seen["202 payment_pending true"] != 19 || seen["200 payment_pending false"] != 20 {
		t.Errorf("answers = %v; want one start, 19 repeats of it, and 20 that found it under way", seen)
	}
	if n := l.value(l.ledger, `SELECT count(*)::text FROM intents`); n != "1" {
		t.Errorf("%s payments at the provider, want 1", n)
	}
	l.finish()
}

func TestRepeatedAndReorderedResults(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(2, sales.UnitRows)
	order := uuid.MustParse(l.buy("anna"))
	intent := l.value(l.shop, `SELECT intent_id FROM payments`)
	var wg sync.WaitGroup
	for range 30 {
		wg.Go(func() {
			if err := patiently(func() error {
				return l.pay.Apply(ctx, order, payments.Intent{ID: intent, Status: payments.Succeeded, Seq: 5})
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for _, old := range []payments.Intent{{ID: intent, Status: payments.Processing}, {ID: intent, Status: payments.Failed, Seq: 4}} {
		if err := l.pay.Apply(ctx, order, old); err != nil {
			t.Error(err)
		}
	}
	l.expectStatus(order.String(), "paid")
	if got := l.value(l.shop, `SELECT status || ' ' || last_event_seq FROM payments`); got != "succeeded 5" {
		t.Errorf("payment = %s; an old event must not change it", got)
	}
	if n := l.value(l.shop, `SELECT count(*)::text FROM outbox`); n != "1" {
		t.Errorf("%s confirmations were queued, want 1", n)
	}
	if err := l.pay.Apply(ctx, order, payments.Intent{ID: "pi_other", Status: payments.Succeeded, Seq: 9}); err == nil {
		t.Error("a result for another intent was accepted")
	}
	// The same webhook, delivered many times at once, also counts once.
	other := uuid.MustParse(l.buy("ben"))
	e := payments.Event{ID: "e1", Type: "payment_intent.succeeded", OrderID: other, Seq: 1,
		IntentID: l.value(l.shop, `SELECT intent_id FROM payments WHERE order_id = $1`, other)}
	for range 20 {
		wg.Go(func() {
			if err := patiently(func() error { return l.pay.Receive(ctx, e) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := l.value(l.shop, `SELECT count(*)::text FROM outbox`); n != "2" {
		t.Errorf("%s confirmations were queued, want 2", n)
	}
	if r := l.finish(); r.Orders["paid"] != 2 {
		t.Errorf("orders = %v", r.Orders)
	}
}

func TestDeclinedPaymentReleasesTheUnit(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.SingleRow)
	l.faults(func(s *payfake.Settings) { s.DeclineRate = 1 })
	order := l.buy("anna")
	l.finalize()
	l.deliver()
	l.expectStatus(order, "payment_failed")
	if r := l.reserve("anna"); r.code != 201 {
		t.Errorf("the unit is free again, but reserve says %s", r)
	}
	l.finish()
}

// The whole point of the design: the provider goes silent, we give the unit up, someone else buys it,
// and then it turns out that the first buyer had paid.
func TestLateSuccessIsRefunded(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	l.faults(func(s *payfake.Settings) { s.CreateDropAfter, s.WebhookDrop = 1, 1 })
	first := l.buy("anna")
	l.finalize() // anna has been charged, and nobody told us
	l.faults(func(s *payfake.Settings) { s.Outage = true })
	l.pass(70 * time.Second)
	l.reconcile()
	l.expectStatus(first, "payment_pending") // the deadline is at 80 s
	l.pass(20 * time.Second)
	l.reconcile()
	l.expectStatus(first, "expired")
	if got := l.value(l.shop, `SELECT payment_unresolved::text FROM orders WHERE id = $1`, first); got != "true" {
		t.Error("the open question about the payment was not recorded")
	}

	l.faults(func(s *payfake.Settings) { s.WebhookDrop = 1 }) // the refund's webhook gets lost too
	second := l.buy("ben")
	l.pass(15 * time.Second)
	l.finalize()
	l.reconcile()
	l.expectStatus(first, "refund_pending")
	l.expectStatus(second, "paid")
	r := l.finish()
	l.expectStatus(first, "refunded")
	if c := r.Coverage; c.Refunds != 1 || c.UnresolvedReleases != 1 || c.AmbiguousCreates != 1 || c.DroppedWebhooks != 2 {
		t.Errorf("coverage = %+v", c)
	}
}

func TestPaymentThatWasNeverCreated(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	l.faults(func(s *payfake.Settings) { s.CreateDropBefore = 1 })
	order := l.buy("anna")
	l.faults(nil)
	l.pass(20 * time.Second)
	l.reconcile()
	l.expectStatus(order, "payment_pending") // the request could still be on its way
	l.pass(15 * time.Second)
	l.reconcile()
	l.expectStatus(order, "payment_failed")

	// Now it arrives after all, and the webhook about it is lost. The buyer must still get the money back.
	l.faults(func(s *payfake.Settings) { s.WebhookDrop = 1 })
	late, err := http.NewRequest("POST", l.payURL+"/v1/payment_intents",
		strings.NewReader(fmt.Sprintf(`{"order_id":%q,"amount":500,"currency":"INR"}`, order)))
	if err != nil {
		t.Fatal(err)
	}
	late.Header.Set("Idempotency-Key", "pay-"+order)
	resp, err := http.DefaultClient.Do(late)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	l.finalize()
	l.pass(15 * time.Second)
	l.reconcile()
	l.expectStatus(order, "refund_pending")
	l.finish()
	l.expectStatus(order, "refunded")
}

func TestDeadlineCancelsAnUndecidedPayment(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	l.faults(func(s *payfake.Settings) { s.ProcessingDelayMS = payfake.Range{Min: 600_000, Max: 600_000} })
	order := l.buy("anna")
	l.pass(90 * time.Second)
	l.reconcile()
	l.expectStatus(order, "payment_failed")
	if r := l.finish(); r.Coverage.DeadlineCancels != 1 {
		t.Errorf("coverage = %+v", r.Coverage)
	}
}

func TestWebhooksAreChecked(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	order := l.buy("anna")
	intent := l.value(l.shop, `SELECT intent_id FROM payments`)
	post := func(body, header string) int {
		req, _ := http.NewRequest("POST", l.url+"/webhooks/payments", strings.NewReader(body))
		req.Header.Set(signature.Header, header)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	event := func(kind, order string) string {
		return fmt.Sprintf(`{"event_id":%q,"type":%q,"intent_id":%q,"order_id":%q,"seq":1,"amount":500}`, uuid.NewString(), kind, intent, order)
	}
	good, now := event("payment_intent.succeeded", order), time.Now()
	for name, c := range map[string]struct {
		body, header string
		want         int
	}{
		"unsigned":      {good, "", 400},
		"wrong key":     {good, signature.Sign([]byte("guess"), []byte(good), now), 400},
		"old":           {good, signature.Sign(webhookKey, []byte(good), now.Add(-time.Hour)), 400},
		"unknown type":  {event("payment_intent.sneezed", order), "", 400},
		"unknown order": {event("payment_intent.succeeded", uuid.NewString()), "", 503},
	} {
		if c.header == "" && name != "unsigned" {
			c.header = signature.Sign(webhookKey, []byte(c.body), now)
		}
		if got := post(c.body, c.header); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	l.expectStatus(order, "payment_pending")
	if n := l.value(l.shop, `SELECT count(*)::text FROM webhook_events`); n != "0" {
		t.Errorf("%s events were marked as seen, although none was applied", n)
	}
	if got := post(good, signature.Sign(webhookKey, []byte(good), now)); got != 200 {
		t.Errorf("a proper webhook: %d", got)
	}
	l.expectStatus(order, "paid")
}

// Two orders for one unit is what the naive strategy does under load. Both get paid, and the audit has to say so.
func TestNaiveSellsOneUnitTwice(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(2, sales.Naive)
	anna, ben := l.reserve("anna").OrderID, l.reserve("ben").OrderID
	l.exec(l.shop, `UPDATE orders SET unit_id = 1`)
	l.exec(l.shop, `UPDATE units SET status = 'available', order_id = NULL WHERE id = 2`)
	l.exec(l.shop, `UPDATE units SET order_id = $1 WHERE id = 1`, ben)
	l.told.Reset()
	l.checkout("anna", anna, l.key())
	l.checkout("ben", ben, l.key())
	l.finalize()
	l.deliver()
	l.expectStatus(anna, "paid")
	l.expectStatus(ben, "paid")
	if err := l.settle(); err != nil {
		t.Fatal(err)
	}
	r, err := l.final()
	if err != nil {
		t.Fatal(err)
	}
	if r.Oversold != 1 || r.DoubleCharged != 0 {
		t.Errorf("oversold %d, double charged %d; want 1 and 0", r.Oversold, r.DoubleCharged)
	}
	for _, v := range r.Violations {
		if v.Invariant != "I2" {
			t.Errorf("only I2 is broken, but the audit also reports %+v", v)
		}
	}
}

// The real strategies refuse to sell a unit that belongs to someone else, and then change nothing at all.
func TestSellingSomeoneElsesUnitFails(t *testing.T) {
	for _, strategy := range []string{sales.SingleRow, sales.UnitRows} {
		t.Run(strategy, func(t *testing.T) {
			t.Parallel()
			l := newLab(t, 1)
			l.open(1, strategy)
			order := l.buy("anna")
			l.exec(l.shop, `UPDATE units SET order_id = $1`, uuid.New())
			err := l.pay.Apply(ctx, uuid.MustParse(order), payments.Intent{ID: l.value(l.shop, `SELECT intent_id FROM payments`), Status: payments.Succeeded, Seq: 1})
			if !errors.Is(err, inventory.ErrBrokenInvariant) {
				t.Fatalf("err = %v, want ErrBrokenInvariant", err)
			}
			if got := l.value(l.shop, `SELECT o.status || ' ' || p.status || ' ' || p.last_event_seq || ' ' || u.status || ' ' || (SELECT count(*) FROM outbox)
				FROM orders o, payments p, units u`); got != "payment_pending processing 0 reserved 0" {
				t.Errorf("after the failure: %s", got)
			}
		})
	}
}

// A buyer checks out in the same moment as the hold runs out. One of the two must win completely.
func TestCheckoutAgainstTheSweeper(t *testing.T) {
	t.Parallel()
	const orders, atOnce = 1000, 10
	l := newLab(t, 1)
	l.open(orders, sales.UnitRows)
	l.exec(l.shop, `INSERT INTO orders (id, sale_id, user_id, unit_id, status, amount_cents, reserved_until)
		SELECT gen_random_uuid(), $1, 'u' || g, g, 'reserved', 500, now() + interval '1 hour' FROM generate_series(1, $2::int) g`, l.sale, orders)
	l.exec(l.shop, `UPDATE units u SET status = 'reserved', order_id = o.id FROM orders o WHERE o.unit_id = u.id`)

	var (
		wg   sync.WaitGroup
		next = make(chan int)
	)
	for range atOnce {
		wg.Go(func() {
			for n := range next {
				user := fmt.Sprint("u", n)
				var order string
				// Around the time that a checkout takes to get to the order, so that either side can win.
				hold := time.Duration(n%12) * 5 * time.Millisecond
				if err := l.shop.Pool.QueryRow(ctx, `UPDATE orders SET reserved_until = clock_timestamp() + $2::interval WHERE user_id = $1 RETURNING id::text`,
					user, hold).Scan(&order); err != nil {
					t.Error(err)
					continue
				}
				var race sync.WaitGroup
				race.Go(func() {
					if r := l.call(user, "POST", "/orders/"+order+"/checkout", user); r.code != 202 && r.code != 410 {
						t.Errorf("checkout: %s", r)
					}
				})
				race.Go(func() {
					time.Sleep(hold + time.Duration(n%5)*time.Millisecond)
					if _, err := l.sweep(ctx); err != nil {
						t.Error(err)
					}
				})
				race.Wait()
			}
		})
	}
	for n := range orders {
		next <- n + 1
	}
	close(next)
	wg.Wait()
	l.api.Wait()
	r, err := audit.Live(ctx, l.shop, l.sale)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Violations) != 0 {
		t.Fatalf("violations = %+v", r.Violations)
	}
	r = l.finish()
	t.Logf("checkout won %d times, the sweeper %d times", r.Orders["paid"], r.Orders["expired"])
	if r.Orders["paid"]+r.Orders["expired"] != orders || r.Orders["paid"] == 0 || r.Orders["expired"] == 0 {
		t.Errorf("orders = %v; want %d in total and some of both", r.Orders, orders)
	}
}

func TestDuplicateMailIsAbsorbed(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	l.buy("anna")
	l.finalize()
	l.deliver()
	l.round("relay", l.relay)
	l.exec(l.shop, `UPDATE outbox SET processed_at = NULL, next_attempt_at = now()`) // as if the worker died before noting it
	l.round("relay", l.relay)
	if r := l.finish(); r.Coverage.DuplicateMails != 1 || r.Coverage.OutboxRetries != 1 {
		t.Errorf("coverage = %+v", r.Coverage)
	}
}

// Resetting a sale must not leave messages behind that nobody can ever deliver.
func TestDeletingASaleLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	l.open(1, sales.UnitRows)
	l.buy("anna")
	l.finalize()
	l.deliver()
	if err := l.shop.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error { return sales.Delete(ctx, tx, l.sale) }); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"payments", "orders", "outbox", "webhook_events"} {
		if n := l.value(l.shop, `SELECT count(*)::text FROM `+table); n != "0" {
			t.Errorf("%s rows left in %s", n, table)
		}
	}
	if n := l.value(l.shop, `SELECT count(*)::text FROM idempotency_keys WHERE endpoint LIKE '%checkout'`); n != "0" {
		t.Errorf("%s checkout keys left", n)
	}
}

// Every kind of damage to the money, the mail or the promises must be found and blamed on the right invariant.
func TestFinalAuditFindsDamage(t *testing.T) {
	t.Parallel()
	l := newLab(t, 1)
	for name, c := range map[string]struct {
		ledger, told      string
		invariant, detail string
		doubleCharged     int
	}{
		"charged twice": {ledger: `INSERT INTO intents (id, idempotency_key, order_id, amount, currency, status, finalize_at)
			SELECT 'pi_2', 'other', order_id, amount, currency, 'succeeded', now() FROM intents`, invariant: "I4", detail: "2 charges that were not refunded", doubleCharged: 1},
		"paid but not charged": {ledger: `DELETE FROM intents`, invariant: "I4", detail: "the provider has no charge"},
		"charge undecided":     {ledger: `UPDATE intents SET status = 'processing'`, invariant: "I4", detail: "still processing"},
		"paid but refunded": {ledger: `INSERT INTO refunds (id, idempotency_key, intent_id, amount, status, finalize_at)
			SELECT 're', 'k', id, amount, 'succeeded', now() FROM intents`, invariant: "I4", detail: "charged 500, refunded 500, but 500 should have stayed"},
		"charge without an order": {ledger: `UPDATE intents SET order_id = 'ghost'`, invariant: "I4", detail: "payment for order ghost"},
		"no mail":                 {ledger: `DELETE FROM messages`, invariant: "I6", detail: "got 0 confirmations"},
		"two mails":               {ledger: `INSERT INTO messages SELECT gen_random_uuid(), order_id, kind FROM messages`, invariant: "I6", detail: "got 2 confirmations"},
		"mail without an order":   {ledger: `INSERT INTO messages VALUES (gen_random_uuid(), 'ghost', 'order_confirmation')`, invariant: "I6", detail: "order ghost"},
		"lost order": {told: `{"user":"ben","op":"reserve","outcome":"reserved","order_id":"gone","unit_id":1}`,
			invariant: "I7", detail: "ben was told reserved on reserve for order gone, but there is no such order"},
		"someone else's order": {told: `{"user":"ben","op":"checkout","outcome":"paid","order_id":"ORDER"}`, invariant: "I7", detail: "belongs to anna"},
		"other unit":           {told: `{"user":"anna","op":"reserve","outcome":"reserved","order_id":"ORDER","unit_id":7}`, invariant: "I7", detail: "not for unit 7"},
		"cancel forgotten":     {told: `{"user":"anna","op":"cancel","outcome":"cancelled","order_id":"ORDER"}`, invariant: "I7", detail: "it is paid"},
	} {
		t.Run(name, func(t *testing.T) {
			l.wipe()
			l.t = t
			l.open(1, sales.UnitRows)
			order := l.buy("anna")
			l.finalize()
			l.finish()
			if c.ledger != "" {
				l.exec(l.ledger, c.ledger)
			}
			l.told.WriteString(strings.ReplaceAll(c.told, "ORDER", order) + "\n")
			r, err := l.final()
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, v := range r.Violations {
				if v.Invariant != c.invariant {
					t.Errorf("also blamed %s: %+v", v.Invariant, v)
				}
				found = found || strings.Contains(strings.Join(v.Samples, "\n"), c.detail)
			}
			if !found || r.DoubleCharged != c.doubleCharged {
				t.Errorf("no violation says %q (double charged %d): %+v", c.detail, r.DoubleCharged, r.Violations)
			}
		})
	}
}
