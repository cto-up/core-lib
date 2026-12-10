package service

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/cto-up/core-lib/api/openapi/core"
)

// SeatGuard is consulted before a user is added to a tenant. Returning an error
// refuses the addition.
//
// Registered by the consumer at boot rather than implemented here, exactly like
// credit-lib's PeriodGrantRule: core owns membership and must stay ignorant of
// plans, entitlements and billing. It knows only "somebody said no".
//
// roles is passed because not every membership consumes a seat — a plan that
// counts LEARNERS should not be charged for adding an admin. The consumer
// decides; core does not interpret roles for this purpose.
type SeatGuard func(ctx context.Context, tenantID string, roles []core.Role) error

var (
	seatGuardMu sync.RWMutex
	seatGuard   SeatGuard
)

// RegisterSeatGuard installs (or replaces) the guard. Idempotent; call at boot
// before serving. nil disables the check, which is the default — an unconfigured
// deployment must not start refusing memberships.
func RegisterSeatGuard(g SeatGuard) {
	seatGuardMu.Lock()
	defer seatGuardMu.Unlock()
	seatGuard = g
}

// CheckSeatGuard runs the registered guard, if any. Exported so the membership
// service can apply the same check at invite and accept — an invitation that
// skipped it would be a way around the cap.
func CheckSeatGuard(ctx context.Context, tenantID string, roles []core.Role) error {
	return checkSeatGuard(ctx, tenantID, roles)
}

// ErrSeatRefused marks a membership the seat guard refused: the tenant has no
// seat left. Handlers answer it with 402, something an admin acts on, never 500.
var ErrSeatRefused = errors.New("seat refused")

// checkSeatGuard runs the registered guard, if any. A refusal wraps both
// ErrSeatRefused and the guard's own error.
func checkSeatGuard(ctx context.Context, tenantID string, roles []core.Role) error {
	seatGuardMu.RLock()
	g := seatGuard
	seatGuardMu.RUnlock()
	if g == nil {
		return nil
	}
	if err := g(ctx, tenantID, roles); err != nil {
		return fmt.Errorf("%w: %w", ErrSeatRefused, err)
	}
	return nil
}
