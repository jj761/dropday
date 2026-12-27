package inventory

import "testing"

func TestSoldOutNeedsProof(t *testing.T) {
	for _, c := range []struct {
		counts Counts
		want   Outcome
	}{
		{Counts{Available: 0, Reserved: 0}, SoldOut},
		{Counts{Available: 0, Reserved: 1}, Unavailable},
		{Counts{Available: 1, Reserved: 0}, Unavailable},
		{Counts{Available: 1, Reserved: 1}, Unavailable},
	} {
		if got := interpret(c.counts); got != c.want {
			t.Errorf("interpret(%+v) = %s, want %s", c.counts, got, c.want)
		}
	}
}

func TestForRejectsUnknownStrategy(t *testing.T) {
	if _, err := For("magic", Options{}); err == nil {
		t.Fatal("want an error")
	}
}
