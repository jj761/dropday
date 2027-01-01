// Package payments moves money. The provider can lose our request, lose its answer, answer late, or
// tell us the same thing twice and in the wrong order. Three rules keep that safe: the provider's
// idempotency key follows from the order, every result goes through one function that ignores what it
// has seen before, and money that arrives too late is sent back.
package payments

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/inventory"
	"dropday/internal/orders"
	"dropday/internal/outbox"
	"dropday/internal/sales"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// ErrNoPayment means the order never reached checkout.
var ErrNoPayment = errors.New("order has no payment")

var (
	results = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dd_payment_results_total", Help: "Provider results that were new to us.",
	}, []string{"status"})
	broken = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dd_payment_invariant_errors_total", Help: "Payments that could not be applied because the stock data contradicts itself.",
	})
)

// Service is the payment side of the shop.
type Service struct {
	DB        *db.DB
	Provider  *Client
	Inventory inventory.Options
	MailURL   string
}

func (s *Service) tx(ctx context.Context, fn func(pgx.Tx) error) error {
	return s.DB.WithTx(ctx, pgx.ReadCommitted, fn)
}

// Outcome is the answer to a checkout.
type Outcome int

// Every outcome.
const (
	Started    Outcome = iota // payment_pending now, and Start must be called after the commit
	Underway                  // an earlier checkout already got here; the order's status says how far
	TooLate                   // the hold has run out
	NotAllowed                // the order has ended in another way
)

// Begin moves a locked order into checkout. The caller commits in every case, because a hold that
// turns out to have run out is ended here.
func (s *Service) Begin(ctx context.Context, tx pgx.Tx, order orders.Order) (Outcome, error) {
	switch order.Status {
	case orders.PaymentPending, orders.Paid:
		return Underway, nil
	case orders.Expired:
		return TooLate, nil
	case orders.Reserved:
	default:
		return NotAllowed, nil
	}
	// clock_timestamp, not now: the transaction may have waited for the lock while the hold ran out.
	tag, err := tx.Exec(ctx, `
		UPDATE orders o SET payment_deadline = o.reserved_until + s.payment_window FROM sales s
		WHERE o.id = $1 AND s.id = o.sale_id AND o.reserved_until > clock_timestamp()`, order.ID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		_, err := s.move(ctx, tx, order, orders.HoldExpired)
		return TooLate, err
	}
	if bugs.Enabled(bugs.SweeperNoLock) {
		if err := slowCheckout(ctx, tx); err != nil {
			return 0, err
		}
	}
	if _, err := s.move(ctx, tx, order, orders.Checkout); err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO payments (order_id, provider_key, status, next_check_at)
		VALUES ($1, $2, 'creating', now() + $3::interval)`, order.ID, payKey(order.ID), checkEvery)
	return Started, err
}

// Start asks the provider for the money. If there is no answer, nothing is lost: the reconciler finds
// out later what became of it.
func (s *Service) Start(ctx context.Context, order orders.Order) error {
	sale, err := s.sale(ctx, order.SaleID)
	if err != nil {
		return err
	}
	intent, err := s.Provider.create(ctx, order.ID, order.AmountCents, sale.Currency)
	if err != nil {
		return err
	}
	return s.Apply(ctx, order.ID, intent)
}

func (s *Service) sale(ctx context.Context, id string) (sales.Sale, error) {
	var sale sales.Sale
	err := s.DB.WithConn(ctx, func(q db.Querier) (err error) {
		sale, err = sales.Get(ctx, q, id)
		return err
	})
	return sale, err
}

// Apply records what the provider says about a payment and moves the order accordingly.
func (s *Service) Apply(ctx context.Context, orderID uuid.UUID, intent Intent) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return s.apply(ctx, tx, orderID, intent) })
}

func (s *Service) apply(ctx context.Context, tx pgx.Tx, orderID uuid.UUID, intent Intent) error {
	order, p, err := lock(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if p.intentID != nil && *p.intentID != intent.ID {
		return fmt.Errorf("order %s has intent %s, but the provider speaks of %s", orderID, *p.intentID, intent.ID)
	}
	var event orders.Event
	switch intent.Status {
	case Processing:
		// Nothing is decided yet. Knowing the intent is all there is to record.
		_, err := tx.Exec(ctx, `
			UPDATE payments SET intent_id = $2, status = CASE WHEN last_event_seq = 0 THEN 'processing' ELSE status END
			WHERE order_id = $1`, orderID, intent.ID)
		return err
	case Succeeded:
		event = orders.PaymentSucceeded
	case Failed, Canceled:
		event = orders.PaymentDeclined
	default:
		return fmt.Errorf("unknown payment status %q", intent.Status)
	}
	if intent.Seq <= p.lastSeq && !bugs.Enabled(bugs.WebhookNoDedupe) {
		return nil // old news
	}
	if bugs.Enabled(bugs.RefundSkip) && event == orders.PaymentSucceeded && !order.Status.Live() {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE payments SET intent_id = $2, status = $3, last_event_seq = $4 WHERE order_id = $1`,
		orderID, intent.ID, intent.Status, intent.Seq); err != nil {
		return err
	}
	effects, err := s.move(ctx, tx, order, event)
	if err != nil {
		if errors.Is(err, inventory.ErrBrokenInvariant) {
			broken.Inc()
			slog.Error("payment not applied", "order", orderID, "err", err)
		}
		return err
	}
	results.WithLabelValues(intent.Status).Inc()
	if bugs.Enabled(bugs.WebhookNoDedupe) && event == orders.PaymentSucceeded && order.Status == orders.Paid {
		effects.SendEmail = true // the state machine would hide the missing check, so that is switched off too
	}
	if effects.SendEmail && bugs.Enabled(bugs.OutboxAfterCommit) {
		s.mailAfterCommit(orderID)
		return nil
	}
	if effects.SendEmail {
		if err := outbox.Write(ctx, tx, outbox.OrderPaid, orderPaid{OrderID: orderID}); err != nil {
			return err
		}
	}
	if effects.RequestRefund {
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (order_id, provider_key, status) VALUES ($1, $2, 'requested')`,
			orderID, refundKey(orderID)); err != nil {
			return err
		}
		return outbox.Write(ctx, tx, outbox.RefundRequested, refundRequested{OrderID: orderID, IntentID: intent.ID, Amount: order.AmountCents})
	}
	return nil
}

// move changes a locked order and its unit.
func (s *Service) move(ctx context.Context, tx pgx.Tx, order orders.Order, event orders.Event) (orders.Effects, error) {
	sale, err := sales.Get(ctx, tx, order.SaleID)
	if err != nil {
		return orders.Effects{}, err
	}
	strategy, err := inventory.For(sale.Strategy, s.Inventory)
	if err != nil {
		return orders.Effects{}, err
	}
	_, effects, err := inventory.Apply(ctx, tx, strategy, sale, order, event)
	return effects, err
}

type payment struct {
	intentID *string
	lastSeq  int
	age      time.Duration
}

// lock takes the order first and the payment second. Everybody uses this order, so nobody deadlocks.
func lock(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) (orders.Order, payment, error) {
	var p payment
	order, err := orders.LockForUpdate(ctx, tx, orderID)
	if err != nil {
		return order, p, err
	}
	err = tx.QueryRow(ctx, `
		SELECT intent_id, last_event_seq, extract(epoch FROM now() - created_at)::float8 * interval '1 second'
		FROM payments WHERE order_id = $1 FOR UPDATE`, orderID).Scan(&p.intentID, &p.lastSeq, &p.age)
	if errors.Is(err, pgx.ErrNoRows) {
		return order, p, ErrNoPayment
	}
	return order, p, err
}

// refunded records that the buyer has the money back.
func (s *Service) refunded(ctx context.Context, tx pgx.Tx, orderID uuid.UUID) error {
	order, err := orders.LockForUpdate(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE refunds SET status = 'succeeded' WHERE order_id = $1`, orderID); err != nil {
		return err
	}
	_, err = s.move(ctx, tx, order, orders.RefundSucceeded)
	return err
}

// Event is a webhook from the provider.
type Event struct {
	ID       string    `json:"event_id"`
	Type     string    `json:"type"`
	IntentID string    `json:"intent_id"`
	OrderID  uuid.UUID `json:"order_id"`
	Seq      int       `json:"seq"`
}

// eventStatus says what each event type tells us about the payment.
var eventStatus = map[string]string{
	"payment_intent.succeeded": Succeeded,
	"payment_intent.failed":    Failed,
	"payment_intent.canceled":  Canceled,
}

const refundSucceeded = "refund.succeeded"

// Valid reports whether the event is one we know how to handle.
func (e Event) Valid() bool {
	return e.ID != "" && e.IntentID != "" && e.OrderID != uuid.Nil && e.Seq > 0 && (eventStatus[e.Type] != "" || e.Type == refundSucceeded)
}

// Receive applies a webhook once. That it was seen is stored together with its effects, so a repeat
// is ignored only if the first one really counted.
func (s *Service) Receive(ctx context.Context, e Event) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO webhook_events (provider_event_id, intent_id, seq, type) VALUES ($1, $2, $3, $4)
			ON CONFLICT DO NOTHING`, e.ID, e.IntentID, e.Seq, e.Type)
		if err != nil || (tag.RowsAffected() == 0 && !bugs.Enabled(bugs.WebhookNoDedupe)) {
			return err
		}
		if e.Type == refundSucceeded {
			return s.refunded(ctx, tx, e.OrderID)
		}
		return s.apply(ctx, tx, e.OrderID, Intent{ID: e.IntentID, Status: eventStatus[e.Type], Seq: e.Seq})
	})
}
