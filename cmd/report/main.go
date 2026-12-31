// Command report turns recorded runs into charts and summaries.
package main

import (
	"errors"
	"fmt"
	"os"

	"dropday/internal/report"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "report:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) >= 1 && args[0] == "final" {
		said, err := report.Final("results/runs", "results", "README.md")
		for _, line := range said {
			fmt.Println(line)
		}
		return err
	}
	if len(args) < 2 || (args[0] != "run" && args[0] != "compare") {
		return errors.New("usage: report run DIR, or report compare DIR [DIR]")
	}
	if args[0] == "run" {
		r, err := report.Build(args[1])
		if err != nil {
			return err
		}
		fmt.Print(report.Table([]report.Result{r}))
		return nil
	}
	results := make([]report.Result, 0, len(args)-1)
	for _, dir := range args[1:] {
		r, err := report.Load(dir)
		if err != nil {
			return err
		}
		results = append(results, r)
	}
	fmt.Print(report.Table(results))
	return nil
}
