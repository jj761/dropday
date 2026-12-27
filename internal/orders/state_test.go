package orders

import (
	"errors"
	"testing"
)

// The expected machine, written as a grid so that every pair is stated. Columns follow AllEvents:
// checkout, cancel, hold expired, succeeded, declined, unreachable, refund succeeded. "" is illegal.
var grid = map[Status][7]Status{
	Reserved:       {PaymentPending, Cancelled, Expired, "", "", "", ""},
	PaymentPending: {"", "", "", Paid, PaymentFailed, Expired, ""},
	Paid:           {"", "", "", Paid, "", "", ""},
	PaymentFailed:  {"", "", "", RefundPending, PaymentFailed, "", ""},
	Expired:        {"", "", "", RefundPending, Expired, "", ""},
	Cancelled:      {"", "", "", RefundPending, Cancelled, "", ""},
	RefundPending:  {"", "", "", RefundPending, "", "", Refunded},
	Refunded:       {"", "", "", Refunded, "", "", Refunded},
}

func TestEveryStatusAndEventPair(t *testing.T) {
	if len(grid) != len(AllStatuses) || len(AllEvents) != 7 {
		t.Fatal("a status or event was added without extending the grid")
	}
	for _, from := range AllStatuses {
		for i, event := range AllEvents {
			want := grid[from][i]
			to, effects, err := Transition(from, event)
			if want == "" {
				if !errors.Is(err, ErrIllegalTransition) || to != from || effects != (Effects{}) {
					t.Errorf("%s + %s: got %s %+v %v, want an error and no change", from, event, to, effects, err)
				}
				continue
			}
			if err != nil || to != want {
				t.Errorf("%s + %s: got %s, %v; want %s", from, event, to, err, want)
			}
		}
	}
}

// These rules must hold for every transition, including ones added later.
func TestEffectsMatchTheStatusChange(t *testing.T) {
	for _, from := range AllStatuses {
		for _, event := range AllEvents {
			to, e, err := Transition(from, event)
			if err != nil {
				continue
			}
			if want := from.Live() && !to.Live(); e.ReleaseUnit != want {
				t.Errorf("%s -> %s: ReleaseUnit = %v, want %v", from, to, e.ReleaseUnit, want)
			}
			becamePaid := from != Paid && to == Paid
			if e.SellUnit != becamePaid || e.SendEmail != becamePaid {
				t.Errorf("%s -> %s: sell = %v, email = %v, want %v", from, to, e.SellUnit, e.SendEmail, becamePaid)
			}
			if want := from != RefundPending && to == RefundPending; e.RequestRefund != want {
				t.Errorf("%s -> %s: RequestRefund = %v, want %v", from, to, e.RequestRefund, want)
			}
		}
	}
}
