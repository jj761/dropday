// Command bench runs experiments against the Compose stack.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"dropday/internal/bench"
	"dropday/internal/report"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: bench EXPERIMENT [--scale-users 0.1]")
	}
	opts := bench.Options{AdminToken: os.Getenv("DD_ADMIN_TOKEN")}
	if opts.AdminToken == "" {
		opts.AdminToken = "dev-admin" // the same default as in the Compose file
	}
	flags := flag.NewFlagSet("bench", flag.ContinueOnError)
	flags.Float64Var(&opts.ScaleUsers, "scale-users", 1, "multiply the number of buyers")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if opts.ScaleUsers <= 0 {
		return errors.New("--scale-users must be positive")
	}
	specs, err := bench.Find("experiments", args[0])
	if err != nil {
		return err
	}
	runner := bench.New(opts)
	if err := runner.Prepare(ctx); err != nil {
		return err
	}
	var (
		results []report.Result
		failed  bool
	)
	for _, spec := range specs {
		res, dir, err := runner.Run(ctx, spec)
		if err != nil {
			return fmt.Errorf("%s: %w", spec.Name, err)
		}
		fmt.Println("results in", dir)
		for _, p := range res.Problems {
			failed = true
			fmt.Println("PROBLEM:", p)
		}
		results = append(results, res)
	}
	fmt.Print("\n", report.Table(results))
	if failed {
		return errors.New("at least one run did not give a valid, expected result")
	}
	return nil
}
