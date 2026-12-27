package api

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	requestSeconds = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "dd_http_request_seconds",
		Help:    "Time to answer a request.",
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"route", "code"})
	reserveAnswers = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "dd_reserve_answers_total",
		Help: "Reserve answers by outcome and by where the answer came from.",
	}, []string{"outcome", "source"})
	replays = promauto.NewCounter(prometheus.CounterOpts{
		Name: "dd_idempotent_replays_total",
		Help: "Repeated requests that were given the stored answer.",
	})
)

type handler func(w http.ResponseWriter, r *http.Request) error

// handle turns a handler that returns an error into an http.Handler.
func handle(h handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		he := toHTTPError(err)
		if he.status == http.StatusInternalServerError {
			slog.Error("request failed", "request_id", w.Header().Get("X-Request-Id"), "path", r.URL.Path, "err", err)
		}
		writeJSON(w, he.status, he.body())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// wrap adds a request id, metrics and panic recovery. Requests are only logged when they fail,
// because one log line per buyer would itself slow the sale down.
func wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w}
		id := uuid.NewString()
		rec.Header().Set("X-Request-Id", id)
		defer func() {
			if p := recover(); p != nil {
				slog.Error("panic", "request_id", id, "panic", p, "stack", string(debug.Stack()))
				if rec.status == 0 {
					writeJSON(rec, http.StatusInternalServerError, fail(http.StatusInternalServerError, "internal").body())
				}
			}
			route := r.Pattern // the pattern, not the path: one series per route, not per order
			if route == "" {
				route = "none"
			}
			requestSeconds.WithLabelValues(route, strconv.Itoa(rec.status)).Observe(time.Since(start).Seconds())
		}()
		next.ServeHTTP(rec, r)
	})
}
