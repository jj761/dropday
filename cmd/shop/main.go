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
	"dropday/internal/bugs"
	"dropday/internal/db"
	"dropday/internal/hints"
	"dropday/internal/inventory"
	"dropday/internal/jobs"
	"dropday/internal/outbox"
	"dropday/internal/payments"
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
	if err := bugs.Announce(); err != nil {
		return err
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
		return db.Migrate(ctx, d, db.ShopSchema)
	case "worker":
		return work(ctx, d)
	default:
		return serve(ctx, d)
	}
}

func serve(ctx context.Context, d *db.DB) error {
	authKey, webhookKey := os.Getenv("DD_AUTH_KEY"), os.Getenv("DD_WEBHOOK_KEY")
	if authKey == "" || webhookKey == "" {
		return errors.New("DD_AUTH_KEY and DD_WEBHOOK_KEY must be set") // an empty key would let anyone forge tokens or payments
	}
	if err := db.MigrateWhenReady(ctx, d, db.ShopSchema); err != nil {
		return err
	}
	rdb := hints.NewRedis(os.Getenv("DD_REDIS"), hints.ReadPatience)
	defer func() { _ = rdb.Close() }()

	srv := api.New(api.Config{
		DB: d, Hints: hints.NewReader(rdb), AuthKey: []byte(authKey),
		AdminToken: os.Getenv("DD_ADMIN_TOKEN"), AllowReset: os.Getenv("DD_ALLOW_RESET") == "1",
		Inventory: inventoryOptions(), Payments: paymentService(d), WebhookKey: []byte(webhookKey),
	})
	err := service.Listen(ctx, map[string]http.Handler{":8080": srv.Public(), ":9101": srv.Admin()})
	srv.Wait()
	return err
}

func paymentService(d *db.DB) *payments.Service {
	return &payments.Service{DB: d, Provider: payments.NewClient(os.Getenv("DD_PAYFAKE_URL")), Inventory: inventoryOptions(), MailURL: os.Getenv("DD_MAIL_URL")}
}

func inventoryOptions() inventory.Options {
	return inventory.Options{FixedOffset: os.Getenv("DD_UNIT_OFFSET") == "off"}
}

// work runs every background job side by side. It is safe to start as many workers as you like.
func work(ctx context.Context, d *db.DB) error {
	if err := db.MigrateWhenReady(ctx, d, db.ShopSchema); err != nil {
		return err
	}
	rdb := hints.NewRedis(os.Getenv("DD_REDIS"), hints.WritePatience)
	defer func() { _ = rdb.Close() }()

	var wg sync.WaitGroup
	start := func(name string, every time.Duration, job jobs.Job) {
		wg.Go(func() { jobs.Loop(ctx, name, every, job) })
	}
	pay := paymentService(d)
	withLag := func(name string, every time.Duration, due string, job jobs.Job) {
		start(name, every, jobs.WithLag(d, name, due, job))
	}
	withLag("expire_holds", time.Second, jobs.DueHolds, jobs.ExpireHolds(d, inventoryOptions()))
	withLag("reconcile_payments", 2*time.Second, jobs.DuePayments, pay.Reconcile)
	withLag("reconcile_refunds", 2*time.Second, jobs.DueRefunds, pay.ReconcileRefunds)
	withLag("outbox", 200*time.Millisecond, jobs.DueMessages, outbox.Relay(d, pay.Senders(pay.MailURL)))
	start("refresh_hints", 250*time.Millisecond, jobs.RefreshHints(d, rdb))
	start("delete_old_keys", time.Hour, jobs.DeleteOldKeys(d))

	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	err := service.Listen(ctx, map[string]http.Handler{":9101": mux})
	wg.Wait()
	return err
}
