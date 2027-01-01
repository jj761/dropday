// Package bugs can break the shop on purpose, one mistake at a time. An experiment turns each bug on
// and then has to be told by the checkers that something is wrong. A checker that has never been seen
// to fail proves nothing.
package bugs

import (
	"fmt"
	"log/slog"
	"os"
	"slices"
)

// Every bug, with the mistake it stands for.
const (
	NoStatusCheck     = "no_skip_locked_check" // a unit is claimed without checking that it is still free
	IdempotencyOff    = "idempotency_off"      // a repeated reserve is treated as a new one
	RandomProviderKey = "random_provider_key"  // the payment is created under a key that nobody can find again
	WebhookNoDedupe   = "webhook_no_dedupe"    // a repeated payment event takes effect again
	SweeperNoLock     = "sweeper_no_lock"      // units of old holds are freed without locking the order; checkouts are slow, so that it shows
	RefundSkip        = "refund_skip"          // money that arrives too late is kept
	OutboxAfterCommit = "outbox_after_commit"  // mail is sent after the commit, not stored with it
	SoldOutOnSkip     = "soldout_on_skip"      // "nothing found" is reported as "sold out"
)

// All lists every bug.
var All = []string{
	NoStatusCheck, IdempotencyOff, RandomProviderKey, WebhookNoDedupe,
	SweeperNoLock, RefundSkip, OutboxAfterCommit, SoldOutOnSkip,
}

var active = os.Getenv("DD_BUG")

// Enabled reports whether a bug is switched on. Without DD_BUG none is.
func Enabled(name string) bool { return active == name }

// Announce warns loudly about an active bug, and refuses a name that does not exist.
func Announce() error {
	if active == "" {
		return nil
	}
	if !slices.Contains(All, active) {
		return fmt.Errorf("DD_BUG=%q is not a known bug", active)
	}
	slog.Error("THIS SHOP IS BROKEN ON PURPOSE", "bug", active)
	return nil
}
