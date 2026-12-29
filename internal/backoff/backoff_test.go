package backoff

import (
	"testing"
	"time"
)

func TestDelay(t *testing.T) {
	for n, want := range map[int]time.Duration{-1: 1, 0: 1, 1: 2, 2: 4, 5: 32, 6: 60, 7: 60, 1000: 60} {
		want *= time.Second
		if got := Delay(n, 0.5); got.Round(time.Millisecond) != want {
			t.Errorf("Delay(%d) = %v, want %v", n, got, want)
		}
		low, high := Delay(n, 0), Delay(n, 1)
		if low.Round(time.Millisecond) != want*8/10 || high.Round(time.Millisecond) != want*12/10 {
			t.Errorf("Delay(%d) ranges from %v to %v, want 20 %% around %v", n, low, high, want)
		}
	}
}
