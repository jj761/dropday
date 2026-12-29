package bench

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Spec is one experiment file.
type Spec struct {
	Name string `yaml:"name"`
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
	} `yaml:"swarm"`
	// Payfake is how the payment provider behaves from the start. What is left out keeps its default.
	Payfake map[string]any `yaml:"payfake"`
	Actions []Action       `yaml:"actions"`
	Expect  struct {
		Oversold bool `yaml:"oversold"`
		Refunds  bool `yaml:"refunds"` // at least one late payment must have been sent back
	} `yaml:"expect"`
}

// Action changes something while the sale is running.
type Action struct {
	AtSeconds float64        `yaml:"at_seconds"` // after the opening
	Payfake   map[string]any `yaml:"payfake"`    // changes only the settings that it names
}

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
	if s.Name == "" || s.Sale.Units <= 0 || s.Swarm.Users <= 0 || s.Swarm.DurationSeconds <= 0 {
		return s, errors.New("name, sale.units, swarm.users and swarm.duration_seconds are required")
	}
	for i, a := range s.Actions {
		if len(a.Payfake) == 0 || a.AtSeconds < 0 || i > 0 && a.AtSeconds < s.Actions[i-1].AtSeconds {
			return s, errors.New("actions need something to do and must be in order of time")
		}
	}
	return s, nil
}
