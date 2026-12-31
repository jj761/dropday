package lin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"dropday/internal/db"
	"dropday/internal/history"

	"github.com/jackc/pgx/v5"
)

// ReadHistory reads history.jsonl.
func ReadHistory(in io.Reader) ([]history.Event, error) {
	var out []history.Event
	lines := bufio.NewScanner(in)
	for lines.Scan() {
		var e history.Event
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("read history: %w", err)
		}
		out = append(out, e)
	}
	return out, lines.Err()
}

// ReadFacts reads what the shop stored about a sale, and the number of its units.
func ReadFacts(ctx context.Context, d *db.DB, sale string) (Facts, int, error) {
	facts, units := Facts{Answers: map[string]Stored{}, Orders: map[string]Order{}}, 0
	err := d.WithTx(ctx, pgx.RepeatableRead, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT total_units FROM sales WHERE id = $1`, sale).Scan(&units); err != nil {
			return fmt.Errorf("sale %q: %w", sale, err)
		}
		rows, err := tx.Query(ctx, `SELECT id::text, user_id, coalesce(unit_id, 0), status FROM orders WHERE sale_id = $1`, sale)
		if err != nil {
			return err
		}
		var (
			id string
			o  Order
		)
		if _, err := pgx.ForEachRow(rows, []any{&id, &o.User, &o.Unit, &o.Status}, func() error { facts.Orders[id] = o; return nil }); err != nil {
			return err
		}
		rows, err = tx.Query(ctx, `SELECT user_id, key, response_status, response_body FROM idempotency_keys WHERE endpoint = $1`,
			"POST /sales/"+sale+"/reserve")
		if err != nil {
			return err
		}
		var (
			user, key string
			status    int
			raw       []byte
		)
		_, err = pgx.ForEachRow(rows, []any{&user, &key, &status, &raw}, func() error {
			a, err := storedAnswer(status, raw)
			facts.Answers[AnswerID(user, key)] = a
			return err
		})
		return err
	})
	return facts, units, err
}

func storedAnswer(status int, raw []byte) (Stored, error) {
	var body struct {
		OrderID     string `json:"order_id"`
		AlreadyHave bool   `json:"already_have"`
		Error       string `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return Stored{}, err
	}
	switch {
	case body.AlreadyHave:
		return Stored{history.AlreadyHave, body.OrderID}, nil
	case status == http.StatusCreated:
		return Stored{history.Reserved, body.OrderID}, nil
	case body.Error == "sold_out", body.Error == "unavailable":
		return Stored{Outcome: body.Error}, nil
	}
	return Stored{}, fmt.Errorf("stored answer with status %d is not understood: %s", status, raw)
}
