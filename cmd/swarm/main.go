// Command swarm simulates the crowd of buyers and records what each one was told.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dropday/internal/swarm"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		slog.Error("swarm stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "sale" {
		return errors.New("usage: swarm sale --sale ID [flags]")
	}
	cfg := swarm.Config{AuthKey: []byte(os.Getenv("DD_AUTH_KEY")), Habits: swarm.DefaultHabits}
	flags := flag.NewFlagSet("sale", flag.ContinueOnError)
	flags.StringVar(&cfg.BaseURL, "url", "http://haproxy:8080", "address of the shop")
	flags.StringVar(&cfg.Sale, "sale", "", "sale to buy from")
	flags.IntVar(&cfg.Users, "users", 1000, "number of buyers")
	flags.IntVar(&cfg.UserOffset, "user-offset", 0, "number of the first buyer")
	flags.DurationVar(&cfg.Duration, "duration", time.Minute, "how long buyers keep arriving")
	flags.Float64Var(&cfg.Spike, "spike", 0.3, "share of buyers who come right at the start")
	flags.Uint64Var(&cfg.Seed, "seed", 1, "seed for arrivals and choices")
	flags.StringVar(&cfg.OutDir, "out", ".", "folder for the results")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if cfg.Sale == "" || cfg.Users <= 0 || cfg.Duration <= 0 || cfg.Spike < 0 || cfg.Spike > 1 {
		return errors.New("--sale is required, --users and --duration must be positive, --spike must be between 0 and 1")
	}
	summary, err := swarm.Run(ctx, cfg)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	return nil
}
