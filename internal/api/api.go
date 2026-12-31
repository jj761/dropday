// Package api is the HTTP side of the shop.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"dropday/internal/auth"
	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/idempotency"
	"dropday/internal/inventory"
	"dropday/internal/orders"
	"dropday/internal/payments"
	"dropday/internal/sales"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	maxBody          = 4 << 10
	operationTimeout = 8 * time.Second
	resetTimeout     = time.Minute
	retryAfterMS     = 1000
)

// Config is what the server needs from the outside.
type Config struct {
	DB         *db.DB
	Hints      *hints.Reader
	AuthKey    []byte
	AdminToken string
	AllowReset bool
	Inventory  inventory.Options
	Payments   *payments.Service
	WebhookKey []byte
}

// Server answers the shop's requests.
type Server struct {
	cfg    Config
	sales  *saleCache
	logins *loginLimiter

	background sync.WaitGroup
}

// New returns a server.
func New(cfg Config) *Server {
	return &Server{cfg: cfg, sales: newSaleCache(cfg.DB), logins: newLoginLimiter()}
}

// Public returns the routes for buyers.
func (s *Server) Public() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /healthz", handle(s.healthz))
	mux.Handle("GET /readyz", handle(s.readyz))
	mux.Handle("POST /auth/dev-login", handle(s.devLogin))
	mux.Handle("GET /sales/{sale}", handle(s.getSale))
	mux.Handle("POST /sales/{sale}/reserve", handle(s.reserve))
	mux.Handle("GET /orders/{id}", handle(s.getOrder))
	mux.Handle("DELETE /orders/{id}", handle(s.cancelOrder))
	mux.Handle("POST /orders/{id}/checkout", handle(s.checkout))
	mux.Handle("POST /webhooks/payments", handle(s.paymentWebhook))
	return wrap(mux)
}

func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	return nil
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.cfg.DB.Pool.Ping(ctx); err != nil {
		return fail(http.StatusServiceUnavailable, "database_unreachable")
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	return nil
}

// user returns the caller, or a 401.
func (s *Server) user(r *http.Request) (string, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if ok {
		if id, valid := auth.Verify(s.cfg.AuthKey, token); valid {
			return id, nil
		}
	}
	return "", fail(http.StatusUnauthorized, "unauthorized")
}

// operation returns a context for work that changes data. It outlives a client that hangs up,
// because stopping halfway would only throw away a database connection and the work done so far.
func operation(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), operationTimeout)
}

func (s *Server) getSale(w http.ResponseWriter, r *http.Request) error {
	sale, startsIn, err := s.sales.get(r.Context(), r.PathValue("sale"))
	if err != nil {
		return err
	}
	status := "live"
	if startsIn > 0 {
		status = "upcoming"
	} else if sale.FinalSoldOut {
		status = "sold_out"
	}
	var available *int // null when we do not know
	if h := s.cfg.Hints.Get(r.Context(), sale.ID); h.Known {
		available = &h.Available
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": sale.ID, "name": sale.Name, "price_cents": sale.PriceCents, "currency": sale.Currency,
		"starts_at": sale.StartsAt, "status": status, "available_hint": available,
	})
	return nil
}

func (s *Server) reserve(w http.ResponseWriter, r *http.Request) error {
	userID, err := s.user(r)
	if err != nil {
		return err
	}
	req, err := idempotentRequest(r, userID)
	if err != nil {
		return err
	}
	if r.Context().Err() != nil {
		return r.Context().Err() // the buyer gave up while the request was waiting, so do no work for them
	}
	ctx, cancel := operation(r)
	defer cancel()

	sale, startsIn, err := s.sales.get(ctx, r.PathValue("sale"))
	if err != nil {
		return err
	}
	if startsIn > 0 {
		reserveAnswers.WithLabelValues("too_early", "db").Inc()
		return fail(http.StatusTooEarly, "too_early").with("retry_after_ms", startsIn.Milliseconds()+1)
	}
	if status, body, ok := s.earlyNo(ctx, sale); ok {
		writeJSON(w, status, body)
		return nil
	}
	strategy, err := inventory.For(sale.Strategy, s.cfg.Inventory)
	if err != nil {
		return err
	}
	rec := &reserveRecorder{req: req}
	err = idempotency.Run(func() error {
		result, err := inventory.Reserve(ctx, s.cfg.DB, strategy, sale, userID, rec)
		if err == nil {
			reserveAnswers.WithLabelValues(string(result.Outcome), "db").Inc()
		}
		return err
	})
	return answer(w, rec.status, rec.body, err)
}

// earlyNo answers from the hints when they say there is nothing to get, which keeps the losing part
// of the crowd away from Postgres. These answers are not stored as idempotent results.
func (s *Server) earlyNo(ctx context.Context, sale sales.Sale) (int, any, bool) {
	hint := s.cfg.Hints.Get(ctx, sale.ID)
	outcome := inventory.Unavailable
	switch {
	case hint.Final || sale.FinalSoldOut:
		outcome = inventory.SoldOut
	case !hint.Known || hint.Available > 0:
		return 0, nil, false
	}
	reserveAnswers.WithLabelValues(string(outcome), "hint").Inc()
	status, body := reserveResponse(inventory.Result{Outcome: outcome}, "hint")
	return status, body, true
}

func reserveResponse(res inventory.Result, source string) (int, map[string]any) {
	switch res.Outcome {
	case inventory.SoldOut:
		return http.StatusConflict, map[string]any{"error": "sold_out", "final": true, "source": source}
	case inventory.Unavailable:
		return http.StatusConflict, map[string]any{"error": "unavailable", "final": false, "retry_after_ms": retryAfterMS, "source": source}
	}
	body := map[string]any{
		"order_id": res.Order.ID, "unit_id": res.Order.UnitID, "reserved_until": res.Order.ReservedUntil, "status": res.Order.Status,
	}
	if res.Outcome == inventory.AlreadyHave {
		body["already_have"] = true
		return http.StatusOK, body
	}
	return http.StatusCreated, body
}

// reserveRecorder stores the answer in the same transaction as the reservation.
type reserveRecorder struct {
	req    idempotency.Request
	status int
	body   []byte
}

func (rr *reserveRecorder) Before(ctx context.Context, tx pgx.Tx) error {
	if bugs.Enabled(bugs.IdempotencyOff) {
		return nil
	}
	return idempotency.Lookup(ctx, tx, rr.req)
}

func (rr *reserveRecorder) After(ctx context.Context, tx pgx.Tx, res inventory.Result) error {
	status, body := reserveResponse(res, "db")
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	rr.status, rr.body = status, raw
	if bugs.Enabled(bugs.IdempotencyOff) {
		return nil
	}
	return idempotency.Store(ctx, tx, rr.req, status, raw)
}

// answer writes the result of an idempotent operation, or the stored one if this was a repeat.
func answer(w http.ResponseWriter, status int, body []byte, err error) error {
	var replay *idempotency.Replay
	if errors.As(err, &replay) {
		replays.Inc()
		w.Header().Set("Idempotent-Replayed", "true")
		writeRaw(w, replay.Status, replay.Body)
		return nil
	}
	if err != nil {
		return err
	}
	writeRaw(w, status, body)
	return nil
}

func idempotentRequest(r *http.Request, userID string) (idempotency.Request, error) {
	key := r.Header.Get("Idempotency-Key")
	if !idempotency.ValidKey(key) {
		return idempotency.Request{}, fail(http.StatusBadRequest, "idempotency_key_required")
	}
	body, err := readBody(r)
	if err != nil {
		return idempotency.Request{}, err
	}
	req, err := idempotency.NewRequest(userID, key, r.Method+" "+r.URL.Path, body)
	if err != nil {
		return idempotency.Request{}, fail(http.StatusBadRequest, "invalid_json")
	}
	return req, nil
}

func readBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, fail(http.StatusBadRequest, "unreadable_body")
	}
	if len(body) > maxBody {
		return nil, fail(http.StatusRequestEntityTooLarge, "body_too_large")
	}
	return body, nil
}

func ownOrder(o orders.Order, userID string) error {
	if o.UserID != userID {
		return fail(http.StatusForbidden, "not_your_order")
	}
	return nil
}

func orderID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return uuid.Nil, orders.ErrNotFound
	}
	return id, nil
}

func (s *Server) getOrder(w http.ResponseWriter, r *http.Request) error {
	userID, err := s.user(r)
	if err != nil {
		return err
	}
	id, err := orderID(r)
	if err != nil {
		return err
	}
	var o orders.Order
	if err := s.cfg.DB.WithConn(r.Context(), func(q db.Querier) (err error) {
		o, err = orders.Get(r.Context(), q, id)
		return err
	}); err != nil {
		return err
	}
	if err := ownOrder(o, userID); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": o.ID, "status": o.Status, "unit_id": o.UnitID, "reserved_until": o.ReservedUntil,
		"payment_deadline": o.PaymentDeadline, "amount_cents": o.AmountCents,
	})
	return nil
}

func (s *Server) cancelOrder(w http.ResponseWriter, r *http.Request) error {
	userID, err := s.user(r)
	if err != nil {
		return err
	}
	id, err := orderID(r)
	if err != nil {
		return err
	}
	ctx, cancel := operation(r)
	defer cancel()
	err = s.cfg.DB.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		o, err := orders.LockForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := ownOrder(o, userID); err != nil {
			return err
		}
		sale, err := sales.Get(ctx, tx, o.SaleID)
		if err != nil {
			return err
		}
		strategy, err := inventory.For(sale.Strategy, s.cfg.Inventory)
		if err != nil {
			return err
		}
		_, _, err = inventory.Apply(ctx, tx, strategy, sale, o, orders.Cancel)
		if errors.Is(err, orders.ErrIllegalTransition) {
			return fail(http.StatusConflict, "invalid_state").with("status", o.Status)
		}
		return err
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": orders.Cancelled})
	return nil
}
