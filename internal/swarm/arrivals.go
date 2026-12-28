package swarm

import (
	"math/rand/v2"
	"slices"
	"time"
)

const (
	spikeBefore = 2 * time.Second // some people start hammering before the sale opens
	spikeAfter  = 3 * time.Second
)

// Arrivals returns when each buyer shows up, relative to the start of the sale, in order.
// A part of them comes in a burst around the start. The rest come at random over the whole duration:
// for a fixed number of buyers, a Poisson process is the same as picking uniform times.
func Arrivals(users int, spike float64, duration time.Duration, rng *rand.Rand) []time.Duration {
	out := make([]time.Duration, users)
	inSpike := int(float64(users) * spike)
	for i := range out {
		if i < inSpike {
			out[i] = -spikeBefore + time.Duration(rng.Int64N(int64(spikeBefore+spikeAfter)))
		} else {
			out[i] = time.Duration(rng.Int64N(int64(duration)))
		}
	}
	slices.Sort(out)
	return out
}
