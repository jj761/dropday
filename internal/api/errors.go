package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net/http"

	"dropday/internal/db"
	"dropday/internal/idempotency"
	"dropday/internal/orders"
	"dropday/internal/sales"
)

// httpError is an answer other than success. Fields are merged into the JSON body.
type httpError struct {
	status int
	code   string
	fields map[string]any
}

func (e *httpError) Error() string { return e.code }

func fail(status int, code string) *httpError { return &httpError{status: status, code: code} }

func (e *httpError) with(key string, value any) *httpError {
	if e.fields == nil {
		e.fields = map[string]any{}
	}
	e.fields[key] = value
	return e
}

func (e *httpError) body() map[string]any {
	body := map[string]any{"error": e.code}
	for k, v := range e.fields {
		body[k] = v
	}
	return body
}

// toHTTPError is the only place that decides which status code an internal error becomes.
func toHTTPError(err error) *httpError {
	var he *httpError
	switch {
	case errors.As(err, &he):
		return he
	case errors.Is(err, db.ErrBusy), errors.Is(err, idempotency.ErrDuplicate),
		// Out of time is also just overload. Sending the same key again is safe, whatever happened.
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		// A random wait keeps the rejected clients from all coming back at once.
		return fail(http.StatusServiceUnavailable, "busy").with("retry_after_ms", 500+rand.IntN(1001)) // #nosec G404 -- only jitter
	case errors.Is(err, idempotency.ErrKeyReused):
		return fail(http.StatusUnprocessableEntity, "idempotency_key_reused")
	case errors.Is(err, sales.ErrNotFound):
		return fail(http.StatusNotFound, "sale_not_found")
	case errors.Is(err, orders.ErrNotFound):
		return fail(http.StatusNotFound, "order_not_found")
	case errors.Is(err, sales.ErrExists):
		return fail(http.StatusConflict, "sale_exists")
	case errors.Is(err, sales.ErrInvalid):
		return fail(http.StatusBadRequest, "invalid_sale").with("detail", err.Error())
	default:
		return fail(http.StatusInternalServerError, "internal")
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		slog.Error("encode response", "err", err)
		status, raw = http.StatusInternalServerError, []byte(`{"error":"internal"}`)
	}
	writeRaw(w, status, raw)
}

func writeRaw(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body) // the client may be gone; there is nobody left to tell
}
