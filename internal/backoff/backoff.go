// Package backoff decides how long to wait before trying again.
package backoff

import "time"

// Longest is the most that Delay asks for, before jitter.
const Longest = 60 * time.Second

// Delay doubles from one second: 1, 2, 4 and so on up to a minute, for n = 0, 1, 2. The random number
// between 0 and 1 moves it by up to 20 % either way, so that things that failed together do not all
// come back together.
func Delay(n int, random float64) time.Duration {
	wait := Longest
	if n < 6 { // 2^6 s is already more than a minute
		wait = time.Second << max(n, 0)
	}
	return time.Duration(float64(wait) * (0.8 + 0.4*random))
}
