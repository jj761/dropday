package bench

import (
	"os"
	"path/filepath"
	"testing"

	"dropday/internal/bugs"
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

func TestX4StaysSilentLongerThanAnyPaymentMayTake(t *testing.T) {
	specs, err := Find("../../experiments", "X4")
	if err != nil {
		t.Fatal(err)
	}
	s := specs[0]
	if len(s.Actions) != 2 || !s.Expect.Refunds {
		t.Fatalf("spec = %+v", s)
	}
	if silent := s.Actions[1].AtSeconds - s.Actions[0].AtSeconds; silent <= s.Sale.ReservationTTLSeconds+s.Sale.PaymentWindowSeconds {
		t.Errorf("the outage lasts %g s, which no payment deadline falls into for certain", silent)
	}
}

func TestFindRejects(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "typo.yaml"), []byte("name: typo\nsales: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	endless := "name: endless\nsale: {units: 1}\nswarm: {users: 1, duration_seconds: 1}\nactions: [{at_seconds: 5, kill: shop}]\n"
	if err := os.WriteFile(filepath.Join(dir, "endless.yaml"), []byte(endless), 0o600); err != nil {
		t.Fatal(err)
	}
	nobug := "name: nobug\nsale: {units: 1}\nswarm: {users: 1, duration_seconds: 1}\nbugs: [{name: misspelled, caught_by: [I1]}]\n"
	if err := os.WriteFile(filepath.Join(dir, "nobug.yaml"), []byte(nobug), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "nope", "../x", "typo", "endless", "nobug"} {
		if _, err := Find(dir, name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestX6CoversEveryBugAndHasAControl(t *testing.T) {
	specs, err := Find("../../experiments", "X6")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range specs[0].Bugs {
		seen[b.Name] = true
	}
	for _, name := range append([]string{noBug}, bugs.All...) {
		if !seen[name] {
			t.Errorf("X6 does not try %s", name)
		}
	}
}
