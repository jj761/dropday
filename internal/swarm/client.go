package swarm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"dropday/internal/history"
)

const (
	requestTimeout = 10 * time.Second
	maxConnections = 4000
)

type client struct {
	http  *http.Client
	base  string
	start time.Time // everything is timed from here, by the monotonic clock
	out   chan<- history.Event

	// A buyer who finds every connection taken waits here, before the request starts. Inside the HTTP
	// client that wait would use up the request's own time, and we would blame the shop for it.
	slots  chan struct{}
	delays chan<- time.Duration // how long each request waited for a slot
}

// slot waits for a free connection. It returns nil when ctx ends first.
func (c *client) slot(ctx context.Context) (release func()) {
	wanted := time.Now()
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil
	}
	c.delays <- time.Since(wanted)
	return func() { <-c.slots }
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		Transport: &http.Transport{
			MaxConnsPerHost: maxConnections, MaxIdleConnsPerHost: maxConnections, MaxIdleConns: maxConnections,
			IdleConnTimeout: 90 * time.Second, DisableCompression: true,
		},
	}
}

type answer struct {
	history.Event
	retryAfter time.Duration
}

type responseBody struct {
	Error        string `json:"error"`
	Status       string `json:"status"`
	OrderID      string `json:"order_id"`
	UnitID       int    `json:"unit_id"`
	AlreadyHave  bool   `json:"already_have"`
	Source       string `json:"source"`
	RetryAfterMS int    `json:"retry_after_ms"`
}

// send makes one request and records it, whatever happens to it. Requests about an existing order name it.
func (c *client) send(ctx context.Context, op, method, path string, b *buyer, key, orderID string) answer {
	release := c.slot(ctx)
	if release == nil {
		return answer{Event: history.Event{Outcome: history.Unknown}} // never sent, so nothing to record
	}
	defer release()
	a := answer{Event: history.Event{User: b.id, Op: op, Key: key, InvokeNS: int64(time.Since(c.start))}}
	body, code, replayed, err := c.roundTrip(ctx, method, path, b.token, key)
	a.ReturnNS = int64(time.Since(c.start))
	a.Code, a.Replayed = code, replayed
	a.Outcome = outcome(op, code, body, err)
	a.OrderID, a.UnitID, a.Source = body.OrderID, body.UnitID, body.Source
	if orderID != "" {
		a.OrderID = orderID
	}
	a.retryAfter = time.Duration(body.RetryAfterMS) * time.Millisecond
	c.out <- a.Event
	return a
}

func (c *client) roundTrip(ctx context.Context, method, path, token, key string) (body responseBody, code int, replayed bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return body, 0, false, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return body, 0, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return body, 0, false, err // the answer was cut off, so we do not know what it said
	}
	// A proxy error page is not JSON. The status code still says enough.
	_ = json.Unmarshal(raw, &body)
	return body, resp.StatusCode, resp.Header.Get("Idempotent-Replayed") == "true", nil
}

func outcome(op string, code int, body responseBody, err error) string {
	switch {
	case err != nil:
		return history.Unknown
	case op == history.OpCancel && code == http.StatusOK:
		return history.Cancelled
	case (op == history.OpCheckout || op == history.OpStatus) && code/100 == 2 && body.Status != "":
		return body.Status
	case body.AlreadyHave:
		return history.AlreadyHave
	case code == http.StatusCreated:
		return history.Reserved
	case code == http.StatusTooEarly:
		return history.TooEarly
	case code == http.StatusServiceUnavailable && body.Error == "busy":
		return history.Busy
	case body.Error == "sold_out":
		return history.SoldOut
	case body.Error == "unavailable":
		return history.Unavailable
	case body.Error == "invalid_state":
		return history.InvalidState
	case body.Error == "expired":
		return history.Expired
	case code >= 500:
		// The proxy or the shop failed on the way, so the request may have been carried out.
		return history.Unknown
	default:
		return history.ServerError + "_" + strconv.Itoa(code)
	}
}

type saleInfo struct {
	Status   string    `json:"status"`
	StartsAt time.Time `json:"starts_at"`
}

func (c *client) sale(ctx context.Context, id string) (saleInfo, error) {
	var info saleInfo
	release := c.slot(ctx)
	if release == nil {
		return info, ctx.Err()
	}
	defer release()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/sales/"+id, nil)
	if err != nil {
		return info, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return info, err
	}
	defer func() { _ = resp.Body.Close() }()
	return info, json.NewDecoder(resp.Body).Decode(&info)
}
