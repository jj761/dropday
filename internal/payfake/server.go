package payfake

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"dropday/internal/db"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var faultsInjected = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "payfake_faults_total", Help: "Faults injected on purpose.",
}, []string{"fault"})

// Config is what the provider needs from the outside.
type Config struct {
	DB         *db.DB
	WebhookURL string
	WebhookKey []byte
	Seed       uint64
}

// Server is the provider.
type Server struct {
	cfg    Config
	db     *db.DB
	http   *http.Client
	chance *chance
}

// New returns a provider without faults.
func New(cfg Config) *Server {
	return &Server{
		cfg: cfg, db: cfg.DB, chance: newChance(cfg.Seed),
		http: &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: deliverAtOnce, IdleConnTimeout: time.Minute}},
	}
}

// Run finalizes payments and delivers webhooks until ctx ends.
func (s *Server) Run(ctx context.Context) {
	go s.loop(ctx, "deliver", s.Deliver)
	s.loop(ctx, "finalize", s.Finalize)
}

func (s *Server) loop(ctx context.Context, name string, round func(context.Context) (int, error)) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if _, err := round(ctx); err != nil && ctx.Err() == nil {
			slog.Error("round failed", "job", name, "err", err)
		}
	}
}

// Set replaces the settings.
func (s *Server) Set(settings Settings) error {
	if err := settings.validate(); err != nil {
		return err
	}
	s.chance.set(settings)
	return nil
}

// API returns the routes that the shop calls. All of them suffer from the injected faults.
func (s *Server) API() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/payment_intents", s.postIntent)
	mux.HandleFunc("GET /v1/payment_intents", s.findIntent)
	mux.HandleFunc("GET /v1/payment_intents/{id}", s.getIntent)
	mux.HandleFunc("POST /v1/payment_intents/{id}/cancel", s.postCancel)
	mux.HandleFunc("POST /v1/refunds", s.postRefund)
	mux.HandleFunc("GET /v1/refunds", s.findRefund)
	return s.faulty(mux)
}

func (s *Server) faulty(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.chance.happens(faultOutage, func(s Settings) float64 {
			if s.Outage {
				return 1
			}
			return 0
		}) {
			hangUp()
		}
		if wait := s.chance.pick(func(s Settings) Range { return s.LatencyMS }); wait > 0 {
			time.Sleep(wait)
		}
		if s.chance.happens(fault5xx, func(s Settings) float64 { return s.Error5xx }) {
			reply(w, http.StatusInternalServerError, errorBody("internal"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hangUp closes the connection without an answer.
func hangUp() { panic(http.ErrAbortHandler) }

func (s *Server) postIntent(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	var in Intent
	if !decode(r, &in) || key == "" || in.OrderID == "" || in.Amount <= 0 || in.Currency == "" {
		reply(w, http.StatusBadRequest, errorBody("invalid_request"))
		return
	}
	if s.chance.happens(faultDropBefore, func(s Settings) float64 { return s.CreateDropBefore }) {
		hangUp()
	}
	lose := s.chance.happens(faultDropAfter, func(s Settings) float64 { return s.CreateDropAfter })
	i, err := s.createIntent(r.Context(), key, in, lose)
	if lose {
		hangUp()
	}
	answer(w, i, err)
}

func (s *Server) getIntent(w http.ResponseWriter, r *http.Request) {
	s.readIntent(w, r, "id", r.PathValue("id"))
}

func (s *Server) findIntent(w http.ResponseWriter, r *http.Request) {
	s.readIntent(w, r, "idempotency_key", r.URL.Query().Get("idempotency_key"))
}

func (s *Server) readIntent(w http.ResponseWriter, r *http.Request, column, value string) {
	var i Intent
	err := s.db.WithConn(r.Context(), func(q db.Querier) (err error) {
		i, err = scanIntent(q.QueryRow(r.Context(), `SELECT `+intentColumns+` FROM intents WHERE `+column+` = $1`, value))
		return err
	})
	answer(w, i, err)
}

func (s *Server) postCancel(w http.ResponseWriter, r *http.Request) {
	i, err := s.cancelIntent(r.Context(), r.PathValue("id"))
	answer(w, i, err)
}

func (s *Server) postRefund(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	var in Refund
	if !decode(r, &in) || key == "" || in.IntentID == "" || in.Amount <= 0 {
		reply(w, http.StatusBadRequest, errorBody("invalid_request"))
		return
	}
	refund, err := s.createRefund(r.Context(), key, in.IntentID, in.Amount)
	answer(w, refund, err)
}

func (s *Server) findRefund(w http.ResponseWriter, r *http.Request) {
	var refund Refund
	err := s.db.WithConn(r.Context(), func(q db.Querier) (err error) {
		refund, err = scanRefund(q.QueryRow(r.Context(), `SELECT `+refundColumns+` FROM refunds WHERE idempotency_key = $1`,
			r.URL.Query().Get("idempotency_key")))
		return err
	})
	answer(w, refund, err)
}

// Stats is what the provider has done so far.
type Stats struct {
	Intents         map[string]int `json:"intents"`
	Refunds         map[string]int `json:"refunds"`
	PendingWebhooks int            `json:"pending_webhooks"`
	Faults          map[string]int `json:"faults"`
	Settings        Settings       `json:"settings"`
}

// Admin returns the routes that experiments use to control the provider. They never fail on purpose.
func (s *Server) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /admin/faults", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, s.chance.current()) })
	// POST starts from a provider without faults. PATCH changes only what is sent.
	mux.HandleFunc("POST /admin/faults", func(w http.ResponseWriter, r *http.Request) { s.change(w, r, DefaultSettings()) })
	mux.HandleFunc("PATCH /admin/faults", func(w http.ResponseWriter, r *http.Request) { s.change(w, r, s.chance.current()) })
	mux.HandleFunc("GET /admin/stats", func(w http.ResponseWriter, r *http.Request) {
		stats, err := s.Stats(r.Context())
		answer(w, stats, err)
	})
	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, r *http.Request) {
		err := s.Reset(r.Context())
		answer(w, map[string]string{"status": "reset"}, err)
	})
	return mux
}

func (s *Server) change(w http.ResponseWriter, r *http.Request, settings Settings) {
	if !decode(r, &settings) {
		reply(w, http.StatusBadRequest, errorBody("invalid_request"))
		return
	}
	if err := s.Set(settings); err != nil {
		reply(w, http.StatusBadRequest, errorBody(err.Error()))
		return
	}
	reply(w, http.StatusOK, settings)
}

// Reset empties the ledger and removes every fault.
func (s *Server) Reset(ctx context.Context) error {
	s.chance.set(DefaultSettings())
	s.chance.forgetCounts()
	return s.db.WithConn(ctx, func(q db.Querier) error {
		_, err := q.Exec(ctx, `TRUNCATE intents, refunds, pending_webhooks`)
		return err
	})
}

// Stats counts what is in the ledger.
func (s *Server) Stats(ctx context.Context) (Stats, error) {
	out := Stats{Intents: map[string]int{}, Refunds: map[string]int{}, Faults: s.chance.counts(), Settings: s.chance.current()}
	err := s.db.WithConn(ctx, func(q db.Querier) error {
		rows, err := q.Query(ctx, `
			SELECT 'intents', status, count(*) FROM intents GROUP BY status
			UNION ALL SELECT 'refunds', status, count(*) FROM refunds GROUP BY status
			UNION ALL SELECT 'webhooks', '', count(*) FROM pending_webhooks WHERE delivered_at IS NULL AND NOT dropped`)
		if err != nil {
			return err
		}
		var (
			kind, status string
			n            int
		)
		_, err = pgx.ForEachRow(rows, []any{&kind, &status, &n}, func() error {
			switch kind {
			case "intents":
				out.Intents[status] = n
			case "refunds":
				out.Refunds[status] = n
			default:
				out.PendingWebhooks = n
			}
			return nil
		})
		return err
	})
	return out, err
}

func decode(r *http.Request, into any) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
	dec.DisallowUnknownFields() // a misspelled fault must not be silently ignored
	return dec.Decode(into) == nil
}

func answer(w http.ResponseWriter, body any, err error) {
	switch {
	case err == nil:
		reply(w, http.StatusOK, body)
	case errors.Is(err, errNotFound):
		reply(w, http.StatusNotFound, errorBody(err.Error()))
	case errors.Is(err, errKeyReused), errors.Is(err, errNotCharged), errors.Is(err, errTooMuch):
		reply(w, http.StatusConflict, errorBody(err.Error()))
	default:
		if !errors.Is(err, context.Canceled) && !errors.Is(err, db.ErrBusy) {
			slog.Error("request failed", "err", err)
		}
		reply(w, http.StatusServiceUnavailable, errorBody("unavailable"))
	}
}

func errorBody(code string) map[string]string { return map[string]string{"error": code} }

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body) // the caller may be gone; there is nobody left to tell
}
