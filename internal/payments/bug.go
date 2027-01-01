package payments

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"time"

	"dropday/internal/outbox"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// slowCheckout belongs to the planted bug in the sweeper. That bug only does damage if a sweep starts after
// a checkout has looked at the time, and before it commits. That is a tenth of a second, which a short sale
// may never hit. So the checkout stays open longer, as it would with a slow disk. A correct sweeper copes.
func slowCheckout(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_sleep(1)`)
	return err
}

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
