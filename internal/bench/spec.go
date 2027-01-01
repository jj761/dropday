package bench

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"dropday/internal/bugs"

	"gopkg.in/yaml.v3"
)

// Spec is one experiment file.
type Spec struct {
	Name string `yaml:"name"`
	// Kind is "sale", the default, or "lin" for a history that the order checker can read.
	Kind string `yaml:"kind"`
	Sale struct {
		Units                 int     `yaml:"units"`
		Strategy              string  `yaml:"strategy"`
		PriceCents            int     `yaml:"price_cents"`
		ReservationTTLSeconds float64 `yaml:"reservation_ttl_seconds"`
		PaymentWindowSeconds  float64 `yaml:"payment_window_seconds"`
	} `yaml:"sale"`
	Swarm struct {
		Users           int     `yaml:"users"`
		DurationSeconds int     `yaml:"duration_seconds"`
		Spike           float64 `yaml:"spike"`
		Seed            uint64  `yaml:"seed"`
		Hurry           float64 `yaml:"hurry"` // makes every human pause this many times shorter
	} `yaml:"swarm"`
	// Payfake is how the payment provider behaves from the start. What is left out keeps its default.
	Payfake map[string]any `yaml:"payfake"`
	Mail    map[string]any `yaml:"mail"` // the same for the mail service
	Actions []Action       `yaml:"actions"`
	Expect  struct {
		Oversold bool `yaml:"oversold"`
		SoldOut  bool `yaml:"sold_out"` // at some moment no unit may be free
		Refunds  bool `yaml:"refunds"`  // at least one late payment must have been sent back
		// EveryPath asks for each recovery path to be needed at least once. Otherwise it was not tested.
		EveryPath bool `yaml:"every_path"`
		// NotLinearizable is for a strategy that is known to be wrong.
		NotLinearizable bool `yaml:"not_linearizable"`
	} `yaml:"expect"`
	// Claims is only for the contention experiment.
	Claims struct {
		Workers  []int     `yaml:"workers"`
		Seconds  int       `yaml:"seconds"` // for each number of workers
		Variants []Variant `yaml:"variants"`
	} `yaml:"claims"`
	// Bugs turns the experiment into a test of the checkers: one run for each planted bug.
	Bugs []Bug `yaml:"bugs"`

	settle func(context.Context) error // replaces the usual wait for the end
}

// Bug is a planted bug and the invariants of which at least one must notice it. "none" is the control
// run without a bug, in which nothing may be reported.
type Bug struct {
	Name     string         `yaml:"name"`
	CaughtBy []string       `yaml:"caught_by"`
	Payfake  map[string]any `yaml:"payfake"` // replaces the settings that it names
	Lin      string         `yaml:"lin"`     // use this order-checker experiment instead of a sale
	Actions  []Action       `yaml:"actions"` // in addition to those of the experiment
	// HoldSeconds replaces how long a unit is held, for a bug that only shows when a hold runs out.
	HoldSeconds float64 `yaml:"reservation_ttl_seconds"`
}

// Kinds of experiments.
const (
	KindSale   = "sale"
	KindLin    = "lin"
	KindClaims = "claims" // contention only, without a crowd
	KindDemo   = "demo"   // naive next to unit_rows, for the dashboard
)

const noBug = "none"

// Find loads an experiment by name. A short name such as X1 stands for every file that starts with "X1-".
func Find(dir, name string) ([]Spec, error) {
	if name == "" || strings.ContainsAny(name, `/\.*?[`) {
		return nil, fmt.Errorf("%q is not an experiment name", name)
	}
	files, err := filepath.Glob(filepath.Join(dir, name+".yaml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		if files, err = filepath.Glob(filepath.Join(dir, name+"-*.yaml")); err != nil {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("there is no experiment %q in %s", name, dir)
	}
	slices.Sort(files)
	specs := make([]Spec, 0, len(files))
	for _, file := range files {
		s, err := load(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		specs = append(specs, s)
	}
	return specs, nil
}

func load(file string) (Spec, error) {
	var s Spec
	raw, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return s, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true) // a misspelled setting must not be silently ignored
	if err := dec.Decode(&s); err != nil {
		return s, err
	}
	if s.Kind == KindClaims {
		if s.Name == "" || s.Sale.Units <= 0 || len(s.Claims.Workers) == 0 || len(s.Claims.Variants) == 0 || s.Claims.Seconds <= 0 {
			return s, errors.New("name, sale.units, claims.workers, claims.seconds and claims.variants are required")
		}
		return s, nil
	}
	if s.Name == "" || s.Sale.Units <= 0 || s.Swarm.Users <= 0 || s.Swarm.DurationSeconds <= 0 {
		return s, errors.New("name, sale.units, swarm.users and swarm.duration_seconds are required")
	}
	if s.Kind == "" {
		s.Kind = KindSale
	}
	if !slices.Contains([]string{KindSale, KindLin, KindDemo, KindClaims}, s.Kind) {
		return s, fmt.Errorf("unknown kind %q", s.Kind)
	}
	if s.Swarm.Hurry == 0 {
		s.Swarm.Hurry = 1
	}
	for _, b := range s.Bugs {
		if b.Name != noBug && (!slices.Contains(bugs.All, b.Name) || len(b.CaughtBy) == 0) {
			return s, fmt.Errorf("bug %q is unknown or has no caught_by", b.Name)
		}
		if _, err := schedule(b.Actions); err != nil {
			return s, err
		}
	}
	_, err = schedule(s.Actions)
	return s, err
}
