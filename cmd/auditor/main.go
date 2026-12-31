// Command auditor checks the stock and money invariants and serves the live results.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"dropday/internal/audit"
	"dropday/internal/dashboard"
	"dropday/internal/db"
	"dropday/internal/lin"
	"dropday/internal/service"
)

const usage = "usage: auditor watch | final --sale ID [--dir RUN] | lin --sale ID --dir RUN | healthcheck"

var errViolations = errors.New("invariants are broken")

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1], os.Args[2:])
	stop()
	switch {
	case errors.Is(err, errViolations):
		os.Exit(3) // the audit worked, and it found something
	case err != nil:
		slog.Error("auditor stopped", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, command string, args []string) error {
	if command == "healthcheck" {
		return service.Healthcheck(ctx, "http://127.0.0.1:8099/healthz")
	}
	d, err := db.Open(ctx, os.Getenv("DD_PG"), 5)
	if err != nil {
		return err
	}
	defer d.Close()
	switch command {
	case "watch":
		w := audit.NewWatcher(d)
		if dsn := os.Getenv("DD_LEDGER_PG"); dsn != "" {
			if w.Ledger, err = db.Open(ctx, dsn, 2); err != nil {
				return err
			}
			defer w.Ledger.Close()
		}
		go w.Run(ctx, time.Second)
		return service.Listen(ctx, map[string]http.Handler{":8099": dashboard.Handler(w, os.Getenv("DD_RUNS_DIR"))})
	case "final":
		return final(ctx, d, args)
	case "lin":
		return checkOrder(ctx, d, args)
	default:
		return errors.New(usage)
	}
}

// checkOrder looks for an order of the requests that explains every answer.
func checkOrder(ctx context.Context, d *db.DB, args []string) error {
	flags := flag.NewFlagSet("lin", flag.ContinueOnError)
	sale := flags.String("sale", "", "sale to check")
	dir := flags.String("dir", "", "run folder with history.jsonl, where lin.json and lin.html are written")
	limit := flags.Duration("limit", 10*time.Minute, "give up after this long")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if !dashboard.ValidDir(*dir) {
		return errors.New("--dir must be a plain folder name")
	}
	folder := filepath.Join(os.Getenv("DD_RUNS_DIR"), *dir)
	f, err := os.Open(filepath.Join(folder, "history.jsonl")) // #nosec G703 G304 -- ValidDir only lets a plain folder name through
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	events, err := lin.ReadHistory(f)
	if err != nil {
		return err
	}
	facts, units, err := lin.ReadFacts(ctx, d, *sale)
	if err != nil {
		return err
	}
	ops, stats, err := lin.Convert(events, facts)
	if err != nil {
		return err
	}
	verdict, err := lin.Check(ops, units, *limit, filepath.Join(folder, "lin.html"))
	if err != nil {
		return err
	}
	verdict.Stats = stats
	out, err := json.MarshalIndent(verdict, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	// #nosec G703 -- ValidDir only lets a plain folder name through
	if err := os.WriteFile(filepath.Join(folder, "lin.json"), append(out, '\n'), 0o600); err != nil {
		return err
	}
	if verdict.Finished && !verdict.Linearizable {
		return errViolations
	}
	return nil
}

func final(ctx context.Context, d *db.DB, args []string) error {
	flags := flag.NewFlagSet("final", flag.ContinueOnError)
	sale := flags.String("sale", "", "sale to audit")
	dir := flags.String("dir", "", "run folder with history.jsonl, where audit_final.json is written")
	if err := flags.Parse(args); err != nil {
		return err
	}
	ledger, err := db.Open(ctx, os.Getenv("DD_LEDGER_PG"), 2)
	if err != nil {
		return err
	}
	defer ledger.Close()
	src := audit.Sources{Shop: d, Ledger: ledger}
	if *dir != "" {
		if !dashboard.ValidDir(*dir) {
			return errors.New("--dir must be a plain folder name")
		}
		// #nosec G703 G304 -- ValidDir only lets a plain folder name through
		f, err := os.Open(filepath.Join(os.Getenv("DD_RUNS_DIR"), *dir, "history.jsonl"))
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		src.History = f
	}
	report, err := audit.Final(ctx, src, *sale)
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(out))
	if *dir != "" {
		file := filepath.Join(os.Getenv("DD_RUNS_DIR"), *dir, "audit_final.json")
		// #nosec G703 -- ValidDir only lets a plain folder name through
		if err := os.WriteFile(file, append(out, '\n'), 0o600); err != nil {
			return err
		}
	}
	if len(report.Violations) > 0 {
		return errViolations
	}
	return nil
}
