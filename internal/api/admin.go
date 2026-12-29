package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"time"

	"dropday/internal/db"
	"dropday/internal/idempotency"
	"dropday/internal/sales"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Admin returns the routes for operators. It is served on its own port.
func (s *Server) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.Handle("GET /healthz", handle(s.healthz))
	mux.Handle("POST /admin/sales", handle(s.adminOnly(s.createSale)))
	mux.Handle("DELETE /admin/sales/{id}", handle(s.adminOnly(s.deleteSale)))
	mux.Handle("GET /admin/stats", handle(s.adminOnly(s.stats)))
	mux.Handle("GET /admin/backlog", handle(s.adminOnly(s.backlog)))
	return wrap(mux)
}

func (s *Server) adminOnly(next handler) handler {
	want := []byte("Bearer " + s.cfg.AdminToken)
	return func(w http.ResponseWriter, r *http.Request) error {
		got := []byte(r.Header.Get("Authorization"))
		// An empty token means admin access is switched off, not open to everyone.
		if s.cfg.AdminToken == "" || subtle.ConstantTimeCompare(got, want) != 1 {
			return fail(http.StatusUnauthorized, "unauthorized")
		}
		return next(w, r)
	}
}

func (s *Server) createSale(w http.ResponseWriter, r *http.Request) error {
	raw, err := readBody(r)
	if err != nil {
		return err
	}
	in := struct {
		ID                    string    `json:"id"`
		Name                  string    `json:"name"`
		TotalUnits            int       `json:"total_units"`
		PriceCents            int       `json:"price_cents"`
		Strategy              string    `json:"strategy"`
		PerUserLimit          int       `json:"per_user_limit"`
		StartsAt              time.Time `json:"starts_at"`
		StartsInSeconds       float64   `json:"starts_in_seconds"`
		ReservationTTLSeconds float64   `json:"reservation_ttl_seconds"`
		PaymentWindowSeconds  float64   `json:"payment_window_seconds"`
	}{PerUserLimit: 1, ReservationTTLSeconds: 120, PaymentWindowSeconds: 60}
	if err := json.Unmarshal(raw, &in); err != nil {
		return fail(http.StatusBadRequest, "invalid_json").with("detail", err.Error())
	}
	seconds := func(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }
	ctx, cancel := operation(r)
	defer cancel()
	var sale sales.Sale
	err = s.cfg.DB.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		err := sales.Create(ctx, tx, sales.New{
			ID: in.ID, Name: in.Name, TotalUnits: in.TotalUnits, PriceCents: in.PriceCents, Strategy: in.Strategy,
			PerUserLimit: in.PerUserLimit, StartsAt: in.StartsAt, StartsIn: seconds(in.StartsInSeconds),
			ReservationTTL: seconds(in.ReservationTTLSeconds), PaymentWindow: seconds(in.PaymentWindowSeconds),
		})
		if err != nil {
			return err
		}
		sale, err = sales.Get(ctx, tx, in.ID)
		return err
	})
	if err != nil {
		return err
	}
	s.sales.forget(sale.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"id": sale.ID, "starts_at": sale.StartsAt, "total_units": sale.TotalUnits})
	return nil
}

func (s *Server) deleteSale(w http.ResponseWriter, r *http.Request) error {
	if !s.cfg.AllowReset {
		return fail(http.StatusForbidden, "reset_not_allowed")
	}
	// Much longer than a buyer's request may take: for every order, Postgres looks for payments and refunds.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), resetTimeout)
	defer cancel()
	id := r.PathValue("id")
	err := s.cfg.DB.WithTx(ctx, pgx.ReadCommitted, func(tx pgx.Tx) error {
		if err := idempotency.DeleteEndpoint(ctx, tx, "POST /sales/"+id+"/reserve"); err != nil {
			return err
		}
		return sales.Delete(ctx, tx, id)
	})
	if err != nil {
		return err
	}
	s.sales.forget(id)
	s.cfg.Hints.Forget(ctx, id)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
	return nil
}

// backlog counts the work that is still going on after the last buyer has left. A sale has settled when
// all of these are zero.
func (s *Server) backlog(w http.ResponseWriter, r *http.Request) error {
	var open, payments, messages int
	if err := s.cfg.DB.WithConn(r.Context(), func(q db.Querier) error {
		return q.QueryRow(r.Context(), `
			SELECT (SELECT count(*) FROM orders WHERE status IN ('reserved', 'payment_pending', 'refund_pending')),
			       (SELECT count(*) FROM payments WHERE status IN ('creating', 'processing', 'unknown')),
			       (SELECT count(*) FROM outbox WHERE processed_at IS NULL)`).Scan(&open, &payments, &messages)
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]int{"open_orders": open, "open_payments": payments, "outbox": messages})
	return nil
}

// stats returns {"sale": {"orders": {"reserved": 3}, "units": {"available": 7}}}.
func (s *Server) stats(w http.ResponseWriter, r *http.Request) error {
	type counts struct {
		Orders map[string]int `json:"orders"`
		Units  map[string]int `json:"units"`
	}
	out := map[string]*counts{}
	err := s.cfg.DB.WithConn(r.Context(), func(q db.Querier) error {
		rows, err := q.Query(r.Context(), `
			SELECT s.id, x.kind, x.status, x.n FROM sales s LEFT JOIN (
				SELECT sale_id, 'orders' AS kind, status, count(*) AS n FROM orders GROUP BY sale_id, status
				UNION ALL
				SELECT sale_id, 'units', status, count(*) FROM units GROUP BY sale_id, status
			) x ON x.sale_id = s.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				sale         string
				kind, status *string
				n            *int
			)
			if err := rows.Scan(&sale, &kind, &status, &n); err != nil {
				return err
			}
			c := out[sale]
			if c == nil {
				c = &counts{Orders: map[string]int{}, Units: map[string]int{}}
				out[sale] = c
			}
			if kind == nil {
				continue
			}
			if *kind == "orders" {
				c.Orders[*status] = *n
			} else {
				c.Units[*status] = *n
			}
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}
