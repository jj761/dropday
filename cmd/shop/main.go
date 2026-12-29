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
	"strconv"
	"sync"
	"syscall"
	"time"

	"dropday/internal/api"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/inventory"
	"dropday/internal/jobs"
	"dropday/internal/service"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const usage = "usage: shop serve | worker | migrate | healthcheck"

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
		return service.Healthcheck(ctx, "http://127.0.0.1:9101/healthz")
	case "serve", "worker", "migrate":
	default:
		return errors.New(usage)
	}
	conns := int64(8)
	if s := os.Getenv("DD_DB_CONNS"); s != "" {
		var err error
		if conns, err = strconv.ParseInt(s, 10, 32); err != nil || conns < 1 {
			return fmt.Errorf("DD_DB_CONNS must be a positive number, not %q", s)
		}
	}
	d, err := db.Open(ctx, os.Getenv("DD_PG"), int32(conns)) // #nosec G115 -- parsed as 32 bits
	if err != nil {
		return err
	}
	defer d.Close()
	switch command {
	case "migrate":
		return db.Migrate(ctx, d)
	case "worker":
		return work(ctx, d)
	default:
		return serve(ctx, d)
	}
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
		Inventory: inventoryOptions(),
	})
	return service.Listen(ctx, map[string]http.Handler{":8080": srv.Public(), ":9101": srv.Admin()})
}

func inventoryOptions() inventory.Options {
	return inventory.Options{FixedOffset: os.Getenv("DD_UNIT_OFFSET") == "off"}
}

// work runs every background job side by side. It is safe to start as many workers as you like.
func work(ctx context.Context, d *db.DB) error {
	if err := migrateWhenReady(ctx, d); err != nil {
		return err
	}
	rdb := hints.NewRedis(os.Getenv("DD_REDIS"), hints.WritePatience)
	defer func() { _ = rdb.Close() }()

	var wg sync.WaitGroup
	start := func(name string, every time.Duration, job jobs.Job) {
		wg.Go(func() { jobs.Loop(ctx, name, every, job) })
	}
	start("expire_holds", time.Second, jobs.ExpireHolds(d, inventoryOptions()))
	start("refresh_hints", 250*time.Millisecond, jobs.RefreshHints(d, rdb))
	start("delete_old_keys", time.Hour, jobs.DeleteOldKeys(d))

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	err := service.Listen(ctx, map[string]http.Handler{":9101": mux})
	wg.Wait()
	return err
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
