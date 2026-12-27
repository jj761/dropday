// Package orders holds the order state machine and the order storage. It knows nothing about units:
// callers carry out the effects a transition asks for, in the same transaction.
package orders

import (
	"errors"
	"fmt"
)

// Status is where an order is in its life.
type Status string

// Every order status.
const (
	Reserved       Status = "reserved"
	PaymentPending Status = "payment_pending"
	Paid           Status = "paid"
	PaymentFailed  Status = "payment_failed"
	Expired        Status = "expired"
	Cancelled      Status = "cancelled"
	RefundPending  Status = "refund_pending"
	Refunded       Status = "refunded"
)

// AllStatuses lists every status, so tests can cover all of them.
var AllStatuses = []Status{Reserved, PaymentPending, Paid, PaymentFailed, Expired, Cancelled, RefundPending, Refunded}

// Live reports whether an order in this status holds a unit and counts against the per-user limit.
func (s Status) Live() bool { return s == Reserved || s == PaymentPending || s == Paid }

// Event is something that happens to an order.
type Event string

// Every event.
const (
	Checkout           Event = "checkout"
	Cancel             Event = "cancel"
	HoldExpired        Event = "hold_expired"
	PaymentSucceeded   Event = "payment_succeeded"
	PaymentDeclined    Event = "payment_declined"    // the provider said failed or canceled
	PaymentUnreachable Event = "payment_unreachable" // the deadline passed and the provider did not answer
	RefundSucceeded    Event = "refund_succeeded"
)

// AllEvents lists every event, so tests can cover all of them.
var AllEvents = []Event{Checkout, Cancel, HoldExpired, PaymentSucceeded, PaymentDeclined, PaymentUnreachable, RefundSucceeded}

// Effects is the work that must happen in the same transaction as the status change.
type Effects struct {
	ReleaseUnit    bool // the unit goes back on sale
	SellUnit       bool // the unit becomes sold
	SendEmail      bool // queue the order confirmation
	RequestRefund  bool // give back a payment that arrived too late
	MarkUnresolved bool // remember that the payment outcome is still unknown
}

// ErrIllegalTransition means the event cannot happen to an order in this status.
var ErrIllegalTransition = errors.New("illegal order transition")

type step struct {
	from  Status
	event Event
}

type outcome struct {
	to      Status
	effects Effects
}

var refund = outcome{RefundPending, Effects{RequestRefund: true}}

// transitions is the whole state machine. A pair that is missing is illegal.
var transitions = map[step]outcome{
	{Reserved, Checkout}:    {PaymentPending, Effects{}},
	{Reserved, Cancel}:      {Cancelled, Effects{ReleaseUnit: true}},
	{Reserved, HoldExpired}: {Expired, Effects{ReleaseUnit: true}},

	{PaymentPending, PaymentSucceeded}:   {Paid, Effects{SellUnit: true, SendEmail: true}},
	{PaymentPending, PaymentDeclined}:    {PaymentFailed, Effects{ReleaseUnit: true}},
	{PaymentPending, PaymentUnreachable}: {Expired, Effects{ReleaseUnit: true, MarkUnresolved: true}},

	// The money arrived after we gave the unit up, so it has to go back.
	{Expired, PaymentSucceeded}:       refund,
	{Cancelled, PaymentSucceeded}:     refund,
	{PaymentFailed, PaymentSucceeded}: refund,
	{RefundPending, RefundSucceeded}:  {Refunded, Effects{}},

	// The provider may tell us the same thing twice. Hearing it again changes nothing.
	{Paid, PaymentSucceeded}:          {Paid, Effects{}},
	{RefundPending, PaymentSucceeded}: {RefundPending, Effects{}},
	{Refunded, PaymentSucceeded}:      {Refunded, Effects{}},
	{Refunded, RefundSucceeded}:       {Refunded, Effects{}},
	{PaymentFailed, PaymentDeclined}:  {PaymentFailed, Effects{}},
	{Expired, PaymentDeclined}:        {Expired, Effects{}},
	{Cancelled, PaymentDeclined}:      {Cancelled, Effects{}},
}

// Transition returns the next status and the effects that go with it. It never changes anything itself.
func Transition(from Status, event Event) (Status, Effects, error) {
	next, ok := transitions[step{from, event}]
	if !ok {
		return from, Effects{}, fmt.Errorf("%w: %s on %s", ErrIllegalTransition, event, from)
	}
	return next.to, next.effects, nil
}
