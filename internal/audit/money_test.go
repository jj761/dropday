package audit

import (
	"strings"
	"testing"
)

func TestARepeatedRequestMustGetTheSameAnswer(t *testing.T) {
	unit := 1
	orders := map[string]storedOrder{"o1": {user: "ben", status: "reserved", unit: &unit}}
	withKey := func(key, outcome string) string {
		return `{"user":"ben","op":"reserve","key":"` + key + `","outcome":"` + outcome + `","order_id":"o1","unit_id":1}` + "\n"
	}
	line := func(outcome string) string { return withKey("k", outcome) }
	for name, c := range map[string]struct {
		history string
		want    int
	}{
		"same answer":      {line("reserved") + line("reserved"), 0},
		"different answer": {line("reserved") + line("already_have"), 1},
		"another request":  {line("reserved") + withKey("k2", "already_have"), 0},
		"no key":           {withKey("", "reserved") + withKey("", "already_have"), 0},
	} {
		var (
			r   Report
			cov Coverage
		)
		if err := checkHistory(strings.NewReader(c.history), &r, orders, &cov); err != nil {
			t.Fatal(err)
		}
		if len(r.Violations) != c.want {
			t.Errorf("%s: violations = %+v", name, r.Violations)
		}
	}
}
