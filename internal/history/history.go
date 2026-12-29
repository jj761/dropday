// Package history defines the record of what buyers asked and what they were told. The simulator
// writes it and the checkers read it, one JSON object per line.
package history

import "strconv"

// Operations.
const (
	OpReserve  = "reserve"
	OpCancel   = "cancel"
	OpCheckout = "checkout"
	OpStatus   = "status" // reading an order; the outcome is the order's status
)

// Outcomes, as the buyer saw them. Unknown means no answer arrived, so it may or may not have worked.
const (
	Reserved       = "reserved"
	AlreadyHave    = "already_have"
	SoldOut        = "sold_out"
	Unavailable    = "unavailable"
	TooEarly       = "too_early"
	Busy           = "busy"
	Cancelled      = "cancelled"
	InvalidState   = "invalid_state"
	Expired        = "expired"
	PaymentPending = "payment_pending"
	Paid           = "paid"
	PaymentFailed  = "payment_failed"
	ServerError    = "error"
	Unknown        = "unknown"
)

// Event is one request. Times are nanoseconds since the simulator started, from a monotonic clock.
type Event struct {
	User     string `json:"user"`
	Op       string `json:"op"`
	Key      string `json:"key,omitempty"`
	InvokeNS int64  `json:"invoke_ns"`
	ReturnNS int64  `json:"return_ns"`
	Code     int    `json:"code"`
	Outcome  string `json:"outcome"`
	OrderID  string `json:"order_id,omitempty"`
	UnitID   int    `json:"unit_id,omitempty"`
	Source   string `json:"source,omitempty"`
	Replayed bool   `json:"replayed,omitempty"`
}

// AppendJSON adds the event and a newline to buf. It is written by hand because a run records
// millions of events, and encoding/json would take CPU away from the simulated buyers.
func (e *Event) AppendJSON(buf []byte) []byte {
	text := func(name, value string) {
		buf = append(buf, name...)
		buf = strconv.AppendQuote(buf, value)
	}
	number := func(name string, value int64) {
		buf = append(buf, name...)
		buf = strconv.AppendInt(buf, value, 10)
	}
	text(`{"user":`, e.User)
	text(`,"op":`, e.Op)
	if e.Key != "" {
		text(`,"key":`, e.Key)
	}
	number(`,"invoke_ns":`, e.InvokeNS)
	number(`,"return_ns":`, e.ReturnNS)
	number(`,"code":`, int64(e.Code))
	text(`,"outcome":`, e.Outcome)
	if e.OrderID != "" {
		text(`,"order_id":`, e.OrderID)
	}
	if e.UnitID != 0 {
		number(`,"unit_id":`, int64(e.UnitID))
	}
	if e.Source != "" {
		text(`,"source":`, e.Source)
	}
	if e.Replayed {
		buf = append(buf, `,"replayed":true`...)
	}
	return append(buf, "}\n"...)
}
