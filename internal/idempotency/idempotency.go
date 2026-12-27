// Package idempotency makes it safe to send the same request twice. The first answer is stored in the
// same transaction as its effects, and every repeat gets that stored answer.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"dropday/internal/db"

	"github.com/jackc/pgx/v5"
)

const maxLoops = 3

var (
	// ErrKeyReused means the key was already used for a different request.
	ErrKeyReused = errors.New("idempotency key was used for a different request")
	// ErrDuplicate means the same request, sent twice at once, was committed by the other copy first.
	ErrDuplicate = errors.New("a duplicate request finished first")
)

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidKey reports whether a client's key is acceptable.
func ValidKey(key string) bool { return keyPattern.MatchString(key) }

// Request identifies one client request.
type Request struct {
	UserID   string
	Key      string
	Endpoint string // method and full path
	Hash     []byte
}

// NewRequest fingerprints a request, so that reusing a key for something else can be detected.
// Bodies that differ only in spacing or field order count as equal.
func NewRequest(userID, key, endpoint string, body []byte) (Request, error) {
	canonical, err := canonicalJSON(body)
	if err != nil {
		return Request{}, err
	}
	sum := sha256.Sum256([]byte(endpoint + "\n" + string(canonical)))
	return Request{UserID: userID, Key: key, Endpoint: endpoint, Hash: sum[:]}, nil
}

func canonicalJSON(body []byte) ([]byte, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber() // keep numbers exactly as sent
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("body is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("body has data after the JSON value")
	}
	return json.Marshal(v) // map keys come out sorted
}

// Replay is the stored answer of an earlier copy of the request. Lookup returns it as an error so
// that the surrounding transaction rolls back and does nothing.
type Replay struct {
	Status int
	Body   []byte
}

func (r *Replay) Error() string { return "request was already answered" }

// Lookup returns nil for a new request, a *Replay for a repeated one, or ErrKeyReused.
func Lookup(ctx context.Context, tx pgx.Tx, req Request) error {
	var (
		replay   Replay
		hash     []byte
		endpoint string
	)
	err := tx.QueryRow(ctx, `
		SELECT response_status, response_body, request_hash, endpoint
		FROM idempotency_keys WHERE user_id = $1 AND key = $2 FOR UPDATE`, req.UserID, req.Key).
		Scan(&replay.Status, &replay.Body, &hash, &endpoint)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up idempotency key: %w", err)
	}
	if endpoint != req.Endpoint || !bytes.Equal(hash, req.Hash) {
		return ErrKeyReused
	}
	return &replay
}

// Store saves the answer. If a duplicate committed first it returns ErrDuplicate, and the whole
// transaction, effects included, must be rolled back.
func Store(ctx context.Context, tx pgx.Tx, req Request, status int, body []byte) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO idempotency_keys (user_id, key, endpoint, request_hash, response_status, response_body)
		VALUES ($1, $2, $3, $4, $5, $6)`, req.UserID, req.Key, req.Endpoint, req.Hash, status, body)
	if db.IsUniqueViolation(err, "idempotency_keys_pkey") {
		return ErrDuplicate
	}
	if err != nil {
		return fmt.Errorf("store idempotency key: %w", err)
	}
	return nil
}

// Run calls fn again when a duplicate won the race. The next Lookup then finds the winner's answer.
func Run(fn func() error) error {
	var err error
	for range maxLoops {
		if err = fn(); !errors.Is(err, ErrDuplicate) {
			return err
		}
	}
	return err
}

// DeleteOlderThan removes old records and returns how many went.
func DeleteOlderThan(ctx context.Context, q db.Querier, age time.Duration) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM idempotency_keys WHERE created_at < now() - $1::interval`, age)
	return tag.RowsAffected(), err
}

// DeleteEndpoint removes every record of one endpoint. It is used when a test sale is reset.
func DeleteEndpoint(ctx context.Context, q db.Querier, endpoint string) error {
	_, err := q.Exec(ctx, `DELETE FROM idempotency_keys WHERE endpoint = $1`, endpoint)
	return err
}
