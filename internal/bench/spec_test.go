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
	unordered := "name: unordered\nsale: {units: 1}\nswarm: {users: 1, duration_seconds: 1}\nactions: [{at_seconds: 5, payfake: {outage: true}}, {at_seconds: 1, payfake: {outage: false}}]\n"
	if err := os.WriteFile(filepath.Join(dir, "unordered.yaml"), []byte(unordered), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "nope", "../x", "typo", "unordered"} {
		if _, err := Find(dir, name); err == nil {
			t.Errorf("%q was accepted", name)
		}
	}
}
