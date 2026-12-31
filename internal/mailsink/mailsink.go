// Package mailsink is a pretend mail service. It accepts every message once and remembers how often
// it was sent, so that an audit can compare the messages with the orders.
package mailsink

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"

	"dropday/internal/db"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Server is the mail service.
type Server struct {
	db *db.DB

	mu     sync.Mutex
	faults Faults
}

// Faults are the shares of requests that go wrong.
type Faults struct {
	Error5xx   float64 `json:"error_5xx"`   // fail before anything is stored
	LoseAnswer float64 `json:"lose_answer"` // store the message, then hang up without saying so
}

// New returns a mail service without faults. Its table is part of payfake.Schema.
func New(d *db.DB) *Server { return &Server{db: d} }

// API returns the route that the shop calls.
func (s *Server) API() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", s.postMessage)
	return mux
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	var in struct {
		EventID uuid.UUID `json:"event_id"`
		OrderID string    `json:"order_id"`
		Kind    string    `json:"kind"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&in) != nil || in.EventID == uuid.Nil || in.OrderID == "" || in.Kind != "order_confirmation" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	faults := s.faults
	s.mu.Unlock()
	if rand.Float64() < faults.Error5xx { // #nosec G404 -- a fault for tests
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	// The same event again is counted but not stored again. That is what makes it safe to send twice.
	err := s.db.WithConn(r.Context(), func(q db.Querier) error {
		_, err := q.Exec(r.Context(), `
			INSERT INTO messages (event_id, order_id, kind) VALUES ($1, $2, $3)
			ON CONFLICT (event_id) DO UPDATE SET deliveries = messages.deliveries + 1`, in.EventID, in.OrderID, in.Kind)
		return err
	})
	if err != nil {
		slog.Warn("message not stored", "err", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if rand.Float64() < faults.LoseAnswer { // #nosec G404 -- a fault for tests
		panic(http.ErrAbortHandler)
	}
	w.WriteHeader(http.StatusOK)
}

// Admin returns the routes that experiments use.
func (s *Server) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /admin/faults", func(w http.ResponseWriter, r *http.Request) {
		var in Faults
		dec := json.NewDecoder(io.LimitReader(r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || min(in.Error5xx, in.LoseAnswer) < 0 || max(in.Error5xx, in.LoseAnswer) > 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.Set(in)
	})
	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, r *http.Request) {
		s.Set(Faults{})
		if err := s.Reset(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	return mux
}

// Set replaces the faults.
func (s *Server) Set(faults Faults) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = faults
}

// Reset forgets every message.
func (s *Server) Reset(ctx context.Context) error {
	return s.db.WithConn(ctx, func(q db.Querier) error {
		_, err := q.Exec(ctx, `TRUNCATE messages`)
		return err
	})
}
