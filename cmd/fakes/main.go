// Command fakes runs the fake payment provider and the fake mail service.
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

	"dropday/internal/db"
	"dropday/internal/mailsink"
	"dropday/internal/payfake"
	"dropday/internal/service"
)

const usage = "usage: fakes payments | mail | healthcheck payments|mail"

const (
	payments = "payments"
	mail     = "mail"
)

var adminPorts = map[string]string{payments: ":9190", mail: ":9191"}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakes:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 2 && args[0] == "healthcheck" && adminPorts[args[1]] != "" {
		return service.Healthcheck(ctx, "http://127.0.0.1"+adminPorts[args[1]]+"/healthz")
	}
	if len(args) != 1 || adminPorts[args[0]] == "" {
		return errors.New(usage)
	}
	d, err := db.Open(ctx, os.Getenv("DD_PG"), 8)
	if err != nil {
		return err
	}
	defer d.Close()
	if err := db.MigrateWhenReady(ctx, d, payfake.Schema); err != nil {
		return err
	}
	if args[0] == mail {
		sink := mailsink.New(d)
		return service.Listen(ctx, map[string]http.Handler{":8091": sink.API(), adminPorts[mail]: sink.Admin()})
	}
	key := os.Getenv("DD_WEBHOOK_KEY")
	if key == "" {
		return errors.New("DD_WEBHOOK_KEY is not set") // an empty key would let anyone forge webhooks
	}
	fake := payfake.New(payfake.Config{DB: d, WebhookURL: os.Getenv("DD_WEBHOOK_URL"), WebhookKey: []byte(key), Seed: 1})
	go fake.Run(ctx)
	return service.Listen(ctx, map[string]http.Handler{":8090": fake.API(), adminPorts[payments]: fake.Admin()})
}
