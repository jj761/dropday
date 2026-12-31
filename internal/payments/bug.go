package payments

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"time"

	"dropday/internal/outbox"

	"github.com/google/uuid"
)

// mailAfterCommit is a planted bug. The mail is sent directly once the transaction is probably done, and
// is lost if the process dies in between. One in ten is dropped to stand for such a crash.
func (s *Service) mailAfterCommit(orderID uuid.UUID) {
	if rand.IntN(10) == 0 { // #nosec G404 -- a planted bug
		return
	}
	time.AfterFunc(200*time.Millisecond, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		payload, err := json.Marshal(orderPaid{OrderID: orderID})
		if err == nil {
			err = s.Senders(s.MailURL)[outbox.OrderPaid](ctx, outbox.Message{EventID: uuid.New(), Payload: payload})
		}
		if err != nil {
			slog.Warn("mail lost", "order", orderID, "err", err)
		}
	})
}
