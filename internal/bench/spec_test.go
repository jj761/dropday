package bench

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindLoadsTheRealExperiments(t *testing.T) {
	specs, err := Find("../../experiments", "X1")
	if err != nil {
		t.Fatal(err)
	}
	if len(specs) != 3 {
		t.Fatalf("X1 has %d experiments, want 3", len(specs))
	}
	for _, s := range specs {
		// The comparison is only fair if nothing but the strategy differs.
		if s.Swarm != specs[0].Swarm || s.Sale.Units != specs[0].Sale.Units || s.Sale.ReservationTTLSeconds != specs[0].Sale.ReservationTTLSeconds {
			t.Errorf("%s has a different crowd or sale", s.Name)
		}
		if s.Expect.Oversold != (s.Sale.Strategy == "naive") {
			t.Errorf("%s expects oversold = %v", s.Name, s.Expect.Oversold)
		}
	}
}

func TestFindRejects(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "typo.yaml"), []byte("name: typo\nsales: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "nope", "../x", "typo"} {
		if _, err := Find(dir, name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}
