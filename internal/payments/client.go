package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"dropday/internal/bugs"

	"github.com/google/uuid"
)

const providerTimeout = 3 * time.Second

var (
	// ErrUnreachable means there was no usable answer. Whatever we asked for may or may not have happened.
	ErrUnreachable = errors.New("payment provider gave no answer")
	// ErrUnknown means the provider has never heard of the payment or refund.
	ErrUnknown = errors.New("payment provider does not know it")
	// ErrRefused means the provider understood the request and said no.
	ErrRefused = errors.New("payment provider refused")
)

// Statuses of an intent at the provider.
const (
	Processing = "processing"
	Succeeded  = "succeeded"
	Failed     = "failed"
	Canceled   = "canceled"
)

// Intent is the provider's record of a payment.
type Intent struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Seq    int    `json:"seq"`
}

// Client talks to the payment provider.
type Client struct {
	base string
	http *http.Client
}

// NewClient returns a client for the provider at the given address.
func NewClient(base string) *Client {
	return &Client{base: base, http: &http.Client{
		Timeout:   providerTimeout,
		Transport: &http.Transport{MaxIdleConnsPerHost: 64, IdleConnTimeout: time.Minute},
	}}
}

// The provider keys follow from the order alone. However often we ask, the provider creates at most
// one payment and one refund per order.
func payKey(order uuid.UUID) string    { return "pay-" + order.String() }
func refundKey(order uuid.UUID) string { return "refund-" + order.String() }

func (c *Client) create(ctx context.Context, order uuid.UUID, amount int, currency string) (Intent, error) {
	key := payKey(order)
	if bugs.Enabled(bugs.RandomProviderKey) {
		key = uuid.NewString()
	}
	var i Intent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents", key,
		map[string]any{"order_id": order, "amount": amount, "currency": currency}, &i)
	return i, err
}

func (c *Client) find(ctx context.Context, order uuid.UUID) (Intent, error) {
	var i Intent
	err := c.call(ctx, http.MethodGet, "/v1/payment_intents?idempotency_key="+url.QueryEscape(payKey(order)), "", nil, &i)
	return i, err
}

func (c *Client) cancel(ctx context.Context, id string) (Intent, error) {
	var i Intent
	err := c.call(ctx, http.MethodPost, "/v1/payment_intents/"+url.PathEscape(id)+"/cancel", "", nil, &i)
	return i, err
}

func (c *Client) refund(ctx context.Context, order uuid.UUID, intentID string, amount int) error {
	return c.call(ctx, http.MethodPost, "/v1/refunds", refundKey(order), map[string]any{"intent_id": intentID, "amount": amount}, nil)
}

func (c *Client) refundStatus(ctx context.Context, order uuid.UUID) (string, error) {
	var r struct {
		Status string `json:"status"`
	}
	err := c.call(ctx, http.MethodGet, "/v1/refunds?idempotency_key="+url.QueryEscape(refundKey(order)), "", nil, &r)
	return r.Status, err
}

func (c *Client) call(ctx context.Context, method, path, key string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	case resp.StatusCode == http.StatusNotFound:
		return ErrUnknown
	case resp.StatusCode/100 == 4:
		return fmt.Errorf("%w: status %d: %s", ErrRefused, resp.StatusCode, raw)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
	case out == nil:
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	return nil
}
