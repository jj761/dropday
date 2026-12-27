// Command shop runs the sale API, its background workers and the database migrations.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dropday/internal/api"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/inventory"
)

const usage = "usage: shop serve | migrate | healthcheck"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1])
	stop()
	if err != nil {
		slog.Error("shop stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, command string) error {
	switch command {
	case "healthcheck":
		return healthcheck(ctx)
	case "serve", "migrate":
	default:
		return errors.New(usage)
	}
	d, err := db.Open(ctx, os.Getenv("DD_PG"), 40)
	if err != nil {
		return err
	}
	defer d.Close()
	if command == "migrate" {
		return db.Migrate(ctx, d)
	}
	return serve(ctx, d)
}

func serve(ctx context.Context, d *db.DB) error {
	authKey := os.Getenv("DD_AUTH_KEY")
	if authKey == "" {
		return errors.New("DD_AUTH_KEY is not set") // an empty key would let anyone forge tokens
	}
	if err := migrateWhenReady(ctx, d); err != nil {
		return err
	}
	rdb := hints.NewRedis(os.Getenv("DD_REDIS"), hints.ReadPatience)
	defer func() { _ = rdb.Close() }()

	srv := api.New(api.Config{
		DB: d, Hints: hints.NewReader(rdb), AuthKey: []byte(authKey),
		AdminToken: os.Getenv("DD_ADMIN_TOKEN"), AllowReset: os.Getenv("DD_ALLOW_RESET") == "1",
		Inventory: inventory.Options{FixedOffset: os.Getenv("DD_UNIT_OFFSET") == "off"},
	})
	return listen(ctx, map[string]http.Handler{":8080": srv.Public(), ":9101": srv.Admin()})
}

// migrateWhenReady keeps trying, because Postgres may still be starting.
func migrateWhenReady(ctx context.Context, d *db.DB) error {
	for {
		err := db.Migrate(ctx, d)
		if err == nil {
			return nil
		}
		slog.Warn("database is not ready, trying again", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// listen serves every address until ctx ends, then lets running requests finish.
func listen(ctx context.Context, handlers map[string]http.Handler) error {
	failed := make(chan error, len(handlers))
	var servers []*http.Server
	for addr, h := range handlers {
		s := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute}
		servers = append(servers, s)
		go func() { failed <- s.ListenAndServe() }()
	}
	slog.Info("listening")
	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	for _, s := range servers {
		err = errors.Join(err, s.Shutdown(stopCtx))
	}
	return err
}

// healthcheck lets the container test itself; its image has no shell or curl.
func healthcheck(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:9101/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}
