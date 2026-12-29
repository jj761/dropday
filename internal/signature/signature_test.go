package signature

import (
	"testing"
	"time"
)

func TestVerify(t *testing.T) {
	key, body, now := []byte("key"), []byte(`{"a":1}`), time.Unix(1_800_000_000, 0)
	good := Sign(key, body, now)
	for name, c := range map[string]struct {
		key, body string
		header    string
		now       time.Time
		ok        bool
	}{
		"valid":                {"key", `{"a":1}`, good, now, true},
		"a little later":       {"key", `{"a":1}`, good, now.Add(299 * time.Second), true},
		"clocks disagree":      {"key", `{"a":1}`, good, now.Add(-299 * time.Second), true},
		"too old":              {"key", `{"a":1}`, good, now.Add(301 * time.Second), false},
		"from the future":      {"key", `{"a":1}`, good, now.Add(-301 * time.Second), false},
		"other key":            {"kex", `{"a":1}`, good, now, false},
		"other body":           {"key", `{"a":2}`, good, now, false},
		"time changed":         {"key", `{"a":1}`, "t=1800000001" + good[len("t=1800000000"):], now, false},
		"empty":                {"key", `{"a":1}`, "", now, false},
		"no sum":               {"key", `{"a":1}`, "t=1800000000", now, false},
		"sum is not hex":       {"key", `{"a":1}`, "t=1800000000,v1=zz", now, false},
		"time is not a number": {"key", `{"a":1}`, "t=x,v1=00", now, false},
	} {
		if err := Verify([]byte(c.key), []byte(c.body), c.header, c.now); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok = %v", name, err, c.ok)
		}
	}
}
