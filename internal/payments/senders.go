package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"dropday/internal/outbox"

	"github.com/google/uuid"
)

type orderPaid struct {
	OrderID uuid.UUID `json:"order_id"`
}

type refundRequested struct {
	OrderID  uuid.UUID `json:"order_id"`
	IntentID string    `json:"intent_id"`
	Amount   int       `json:"amount"`
}

// Senders says where each outbox message goes. All of them are safe to repeat: the mail service knows
// the event id, and the provider knows the refund key.
func (s *Service) Senders(mailURL string) map[string]outbox.Sender {
	mail := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: time.Minute}}
	return map[string]outbox.Sender{
		outbox.OrderPaid: func(ctx context.Context, m outbox.Message) error {
			var p orderPaid
			if err := json.Unmarshal(m.Payload, &p); err != nil {
				return err
			}
			body, err := json.Marshal(map[string]any{"event_id": m.EventID, "order_id": p.OrderID, "kind": "order_confirmation"})
			if err != nil {
				return err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, mailURL+"/v1/messages", bytes.NewReader(body))
			if err != nil {
				return err
			}
			resp, err := mail.Do(req)
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("mail service: status %d", resp.StatusCode)
			}
			return nil
		},
		outbox.RefundRequested: func(ctx context.Context, m outbox.Message) error {
			var p refundRequested
			if err := json.Unmarshal(m.Payload, &p); err != nil {
				return err
			}
			return s.Provider.refund(ctx, p.OrderID, p.IntentID, p.Amount)
		},
	}
}
