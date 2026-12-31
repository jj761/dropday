package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"dropday/internal/db"
	"dropday/internal/history"

	"github.com/jackc/pgx/v5"
)

// Sources is everything a final audit looks at. Without a ledger the money and the mail are not
// checked, and without a history neither is what buyers were told. The report says what was checked.
type Sources struct {
	Shop    *db.DB
	Ledger  *db.DB    // the provider's own database, which also holds the received mail
	History io.Reader // history.jsonl of the simulator
}

// Coverage counts how often each recovery path was needed. An experiment that never needed one has
// not shown that it works.
type Coverage struct {
	ExpiredHolds       int `json:"expired_holds"`
	Cancellations      int `json:"cancellations"`
	Replays            int `json:"idempotent_replays"`
	AlreadyHave        int `json:"already_have_answers"`
	BusyAnswers        int `json:"busy_answers"`
	DuplicateWebhooks  int `json:"duplicate_webhooks_absorbed"`
	DroppedWebhooks    int `json:"dropped_webhooks_recovered"`
	AmbiguousCreates   int `json:"ambiguous_creates_resolved"`
	CreatesNeverMade   int `json:"creates_that_never_happened"`
	DeadlineCancels    int `json:"deadline_cancels"`
	UnresolvedReleases int `json:"released_with_payment_unresolved"`
	Refunds            int `json:"refunds_issued"`
	DuplicateMails     int `json:"duplicate_mails_absorbed"`
	OutboxRetries      int `json:"outbox_retries"`
}

type storedOrder struct {
	user, status string
	unit         *int
	price        int
	payment      string // "" if checkout never started
}

func (o storedOrder) paymentKnown() bool {
	return o.payment == "succeeded" || o.payment == "failed" || o.payment == "canceled"
}

// add records a violation found outside SQL.
func (r *Report) add(invariant, name, format string, args ...any) {
	i := slices.IndexFunc(r.Violations, func(v Violation) bool { return v.Invariant == invariant && v.Check == name })
	if i < 0 {
		r.Violations = append(r.Violations, Violation{Invariant: invariant, Check: name})
		i = len(r.Violations) - 1
	}
	v := &r.Violations[i]
	v.Count++
	if len(v.Samples) < maxSamples {
		v.Samples = append(v.Samples, fmt.Sprintf(format, args...))
	}
}

func readOrders(ctx context.Context, tx pgx.Tx, sale string, cov *Coverage) (map[string]storedOrder, error) {
	*cov = Coverage{}
	out := map[string]storedOrder{}
	rows, err := tx.Query(ctx, `
		SELECT o.id::text, o.user_id, o.status, o.unit_id, o.amount_cents, coalesce(p.status, ''), o.payment_unresolved,
		       p.order_id IS NOT NULL AND p.intent_id IS NULL AND p.status IN ('unknown', 'failed')
		FROM orders o LEFT JOIN payments p ON p.order_id = o.id WHERE o.sale_id = $1`, sale)
	if err != nil {
		return nil, err
	}
	var (
		id                    string
		o                     storedOrder
		unresolved, neverMade bool
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &o.user, &o.status, &o.unit, &o.price, &o.payment, &unresolved, &neverMade}, func() error {
		out[id] = o
		o.unit = nil
		switch {
		case unresolved:
			cov.UnresolvedReleases++
		case o.status == "expired":
			cov.ExpiredHolds++
		case o.status == "cancelled":
			cov.Cancellations++
		}
		if neverMade {
			cov.CreatesNeverMade++
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return out, tx.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM refunds r JOIN orders o ON o.id = r.order_id WHERE o.sale_id = $1),
		       (SELECT coalesce(sum(greatest(m.attempts - 1, 0)), 0) FROM outbox m JOIN orders o ON o.id::text = m.payload->>'order_id' WHERE o.sale_id = $1)`,
		sale).Scan(&cov.Refunds, &cov.OutboxRetries)
}

// checkMoney compares the orders with the provider's own books (I4).
func checkMoney(ctx context.Context, tx pgx.Tx, r *Report, orders map[string]storedOrder) (strangers map[string][]string, err error) {
	strangers = map[string][]string{} // order ids at the provider that this sale does not have
	rows, err := tx.Query(ctx, `
		SELECT i.order_id, count(*) FILTER (WHERE i.status = 'succeeded'), count(*) FILTER (WHERE i.status = 'processing'),
		       coalesce(sum(i.amount) FILTER (WHERE i.status = 'succeeded'), 0),
		       coalesce(sum(b.back), 0),
		       count(*) FILTER (WHERE i.status = 'succeeded' AND coalesce(b.back, 0) < i.amount)
		FROM intents i
		LEFT JOIN (SELECT intent_id, sum(amount) back FROM refunds WHERE status = 'succeeded' GROUP BY intent_id) b ON b.intent_id = i.id
		GROUP BY i.order_id`)
	if err != nil {
		return nil, err
	}
	var (
		id                               string
		charges, open, taken, back, kept int
		seen                             = map[string]bool{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &charges, &open, &taken, &back, &kept}, func() error {
		o, ok := orders[id]
		if !ok {
			strangers[id] = append(strangers[id], "payment")
			return nil
		}
		seen[id] = true
		if open > 0 {
			r.add("I4", "charge still undecided", "order %s is %s, but %d of its charges are still processing", id, o.status, open)
		}
		if kept > 1 {
			r.DoubleCharged++
			r.add("I4", "charged more than once", "order %s has %d charges that were not refunded", id, kept)
		}
		if want := o.owed(); taken-back != want {
			r.add("I4", "money does not match the order", "order %s is %s: charged %d, refunded %d, but %d should have stayed", id, o.status, taken, back, want)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for id, o := range orders {
		if !seen[id] && o.owed() > 0 {
			r.add("I4", "money does not match the order", "order %s is paid, but the provider has no charge for it", id)
		}
	}
	return strangers, nil
}

func (o storedOrder) owed() int {
	if o.status == "paid" {
		return o.price
	}
	return 0
}

// checkMail compares the orders with the mail that arrived (I6).
func checkMail(ctx context.Context, tx pgx.Tx, r *Report, orders map[string]storedOrder, strangers map[string][]string) error {
	rows, err := tx.Query(ctx, `SELECT order_id, count(*) FROM messages GROUP BY order_id`)
	if err != nil {
		return err
	}
	var (
		id   string
		n    int
		seen = map[string]int{}
	)
	if _, err := pgx.ForEachRow(rows, []any{&id, &n}, func() error { seen[id] = n; return nil }); err != nil {
		return err
	}
	for id, n := range seen {
		o, ok := orders[id]
		if !ok {
			strangers[id] = append(strangers[id], "mail")
		} else if o.status != "paid" {
			r.add("I6", "confirmation for an unpaid order", "order %s is %s, but got %d confirmations", id, o.status, n)
		}
	}
	for id, o := range orders {
		if o.status == "paid" && seen[id] != 1 {
			r.add("I6", "paid order without exactly one confirmation", "order %s is paid and got %d confirmations", id, seen[id])
		}
	}
	return nil
}

// checkStrangers reports payments and mail for orders that no sale has.
func checkStrangers(ctx context.Context, tx pgx.Tx, r *Report, strangers map[string][]string) error {
	ids := make([]string, 0, len(strangers))
	for id := range strangers {
		ids = append(ids, id)
	}
	rows, err := tx.Query(ctx, `SELECT x FROM unnest($1::text[]) x WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.id::text = x)`, ids)
	if err != nil {
		return err
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range missing {
		for _, kind := range strangers[id] {
			if kind == "payment" {
				r.add("I4", "payment for an order that does not exist", "the provider has a payment for order %s", id)
			} else {
				r.add("I6", "confirmation for an order that does not exist", "a confirmation was sent for order %s", id)
			}
		}
	}
	return err
}

func measureRecovery(ctx context.Context, tx pgx.Tx, orders map[string]storedOrder, cov *Coverage) error {
	rows, err := tx.Query(ctx, `
		SELECT 'duplicate', order_id, (count(*) - 1)::int FROM pending_webhooks WHERE delivered_at IS NOT NULL GROUP BY event_id, order_id HAVING count(*) > 1
		UNION ALL SELECT 'dropped', order_id, count(*)::int FROM pending_webhooks WHERE dropped GROUP BY order_id
		UNION ALL SELECT 'ambiguous', order_id, count(*)::int FROM intents WHERE answer_lost GROUP BY order_id
		UNION ALL SELECT 'canceled', order_id, count(*)::int FROM intents WHERE status = 'canceled' GROUP BY order_id
		UNION ALL SELECT 'mail', order_id, sum(deliveries - 1)::int FROM messages GROUP BY order_id HAVING sum(deliveries) > count(*)`)
	if err != nil {
		return err
	}
	var (
		kind, id string
		n        int
	)
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &n}, func() error {
		o, ok := orders[id]
		switch {
		case !ok:
		case kind == "duplicate":
			cov.DuplicateWebhooks += n
		case kind == "dropped" && o.paymentKnown():
			cov.DroppedWebhooks += n
		case kind == "ambiguous" && o.paymentKnown():
			cov.AmbiguousCreates += n
		case kind == "canceled":
			cov.DeadlineCancels += n
		case kind == "mail":
			cov.DuplicateMails += n
		}
		return nil
	})
	return err
}

// afterCheckout are the statuses an order can end in once checkout was accepted.
var afterCheckout = []string{"paid", "payment_failed", "expired", "refunded"}

// checkHistory makes sure that nothing a buyer was told has been lost (I7).
func checkHistory(in io.Reader, r *Report, orders map[string]storedOrder, cov *Coverage) error {
	type request struct{ user, key string }
	first := map[request]history.Event{} // the first clear answer to each successful reserve
	lines := bufio.NewScanner(in)
	for lines.Scan() {
		line := lines.Bytes()
		if bytes.Contains(line, []byte(`"outcome":"busy"`)) {
			cov.BusyAnswers++
			continue
		}
		if !bytes.Contains(line, []byte(`"order_id"`)) {
			continue
		}
		var e history.Event
		if err := json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("read history: %w", err)
		}
		if e.Replayed {
			cov.Replays++
		}
		if e.Outcome == history.AlreadyHave {
			cov.AlreadyHave++
		}
		// Without a key there is no telling whether two requests are the same one.
		if e.Op == history.OpReserve && e.Key != "" && promised(e) {
			id := request{e.User, e.Key}
			if f, ok := first[id]; !ok {
				first[id] = e
			} else if f.Outcome != e.Outcome || f.OrderID != e.OrderID {
				r.add("I7", "one request, two answers", "%s sent request %s more than once and was told %s for order %s, then %s for order %s",
					e.User, e.Key, f.Outcome, f.OrderID, e.Outcome, e.OrderID)
			}
		}
		o, exists := orders[e.OrderID]
		lost := func(format string, args ...any) {
			r.add("I7", "answer that did not last", "%s was told %s on %s for order %s, but %s",
				e.User, e.Outcome, e.Op, e.OrderID, fmt.Sprintf(format, args...))
		}
		switch {
		case !promised(e):
		case !exists:
			lost("there is no such order")
		case o.user != e.User:
			lost("it belongs to %s", o.user)
		case e.UnitID != 0 && (o.unit == nil || *o.unit != e.UnitID):
			lost("it is not for unit %d", e.UnitID)
		case e.Outcome == history.Paid && o.status != "paid",
			e.Outcome == history.Cancelled && o.status != "cancelled",
			e.Outcome == history.PaymentPending && !slices.Contains(afterCheckout, o.status):
			lost("it is %s", o.status)
		}
	}
	return lines.Err()
}

func promised(e history.Event) bool {
	switch e.Outcome {
	case history.Reserved, history.AlreadyHave, history.PaymentPending, history.Paid, history.Cancelled:
		return true
	}
	return false
}

// Final checks everything the sources allow, for a sale that has settled.
func Final(ctx context.Context, src Sources, sale string) (Report, error) {
	var (
		cov    Coverage
		orders map[string]storedOrder
	)
	r, err := run(ctx, src.Shop, sale, append(append([]check{}, continuous...), settled...), func(tx pgx.Tx) (err error) {
		orders, err = readOrders(ctx, tx, sale, &cov)
		return err
	})
	if err != nil {
		return r, err
	}
	r.Checked = append(r.Checked, "I5")
	r.Coverage = &cov
	if src.Ledger != nil {
		strangers := map[string][]string{}
		err := src.Ledger.WithTx(ctx, pgx.RepeatableRead, func(tx pgx.Tx) (err error) {
			if strangers, err = checkMoney(ctx, tx, &r, orders); err != nil {
				return err
			}
			return errors.Join(checkMail(ctx, tx, &r, orders, strangers), measureRecovery(ctx, tx, orders, &cov))
		})
		if err != nil {
			return r, fmt.Errorf("audit the ledger: %w", err)
		}
		if err := src.Shop.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error { return checkStrangers(ctx, tx, &r, strangers) }); err != nil {
			return r, err
		}
		r.Checked = append(r.Checked, "I4", "I6")
	}
	if src.History != nil {
		if err := checkHistory(src.History, &r, orders, &cov); err != nil {
			return r, err
		}
		r.Checked = append(r.Checked, "I7")
	}
	slices.Sort(r.Checked)
	return r, nil
}
