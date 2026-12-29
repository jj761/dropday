package payfake

import (
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

// Range is a span of milliseconds to pick from.
type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// Settings say how the provider behaves, and which faults it injects. Rates are between 0 and 1.
type Settings struct {
	ProcessingDelayMS Range   `json:"processing_delay_ms"`
	RefundDelayMS     Range   `json:"refund_delay_ms"`
	DeclineRate       float64 `json:"decline_rate"`

	CreateDropBefore float64 `json:"create_drop_before"` // hang up without charging
	CreateDropAfter  float64 `json:"create_drop_after"`  // charge, then hang up without answering
	Error5xx         float64 `json:"error_5xx"`          // answer 500 without doing anything
	LatencyMS        Range   `json:"latency_ms"`         // extra time for every API call
	WebhookDuplicate float64 `json:"webhook_duplicate"`  // deliver an event twice
	WebhookDrop      float64 `json:"webhook_drop"`       // never deliver an event
	WebhookDelayMS   Range   `json:"webhook_delay_ms"`   // deliver late, and so out of order
	Outage           bool    `json:"outage"`             // hang up on every API call
}

// DefaultSettings is a provider without faults.
func DefaultSettings() Settings {
	return Settings{ProcessingDelayMS: Range{300, 1500}, RefundDelayMS: Range{200, 800}, DeclineRate: 0.03}
}

func (s Settings) validate() error {
	for _, p := range []float64{s.DeclineRate, s.CreateDropBefore, s.CreateDropAfter, s.Error5xx, s.WebhookDuplicate, s.WebhookDrop} {
		if p < 0 || p > 1 {
			return errors.New("rates must be between 0 and 1")
		}
	}
	for _, r := range []Range{s.ProcessingDelayMS, s.RefundDelayMS, s.LatencyMS, s.WebhookDelayMS} {
		if r.Min < 0 || r.Max < r.Min {
			return errors.New("ranges need 0 <= min <= max")
		}
	}
	return nil
}

// Every kind of injected fault that is counted.
const (
	faultDropBefore = "create_drop_before"
	faultDropAfter  = "create_drop_after"
	fault5xx        = "error_5xx"
	faultDuplicate  = "webhook_duplicate"
	faultDrop       = "webhook_drop"
	faultOutage     = "outage"
)

// chance holds the settings, the dice and the count of what they decided.
type chance struct {
	mu       sync.Mutex
	rng      *rand.Rand
	settings Settings
	injected map[string]int
}

func newChance(seed uint64) *chance {
	return &chance{
		rng:      rand.New(rand.NewPCG(seed, 0)), // #nosec G404 -- tests need to repeat a run
		settings: DefaultSettings(), injected: map[string]int{},
	}
}

func (c *chance) current() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

func (c *chance) set(s Settings) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settings = s
}

func (c *chance) forgetCounts() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.injected = map[string]int{}
}

func (c *chance) counts() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int, len(c.injected))
	for k, v := range c.injected {
		out[k] = v
	}
	return out
}

// happens rolls the dice for a fault and counts it if it is to happen.
func (c *chance) happens(fault string, rate func(Settings) float64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rng.Float64() >= rate(c.settings) {
		return false
	}
	c.injected[fault]++
	faultsInjected.WithLabelValues(fault).Inc()
	return true
}

func (c *chance) declined() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rng.Float64() < c.settings.DeclineRate
}

func (c *chance) pick(of func(Settings) Range) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := of(c.settings)
	return time.Duration(r.Min+c.rng.IntN(r.Max-r.Min+1)) * time.Millisecond
}
