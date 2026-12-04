package mailer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// ConnectionAccount reads a tenant's email_smtp connection.
type ConnectionAccount func(ctx context.Context, tenantID, connectionID string) (Account, error)

var connectionAccounts atomic.Pointer[ConnectionAccount]

// RegisterConnectionAccounts plugs the product's connection store in. Called
// at boot; without it every organization uses the platform's sender.
func RegisterConnectionAccounts(f ConnectionAccount) {
	if f == nil {
		connectionAccounts.Store(nil)
		return
	}
	connectionAccounts.Store(&f)
}

// ErrAccountUnavailable is an organization's account that cannot be read.
var ErrAccountUnavailable = errors.New("the organization's email account cannot be read")

// SendSystem delivers a message the product writes, by the organization's own
// account when it chose one (ADR 108), and by the platform's otherwise.
//
// It never falls back from the one to the other: an organization may have
// chosen its server so that its email does not pass through ours.
func SendSystem(ctx context.Context, m Message) error {
	a, replyTo, err := systemSender(ctx, m)
	if err != nil {
		record(ctx, a, m, "", err, false)
		return err
	}
	if m.ReplyTo == "" {
		m.ReplyTo = replyTo
	}
	return Send(ctx, a, m)
}

func systemSender(ctx context.Context, m Message) (Account, string, error) {
	accounts, log := connectionAccounts.Load(), installed.Load()
	if accounts == nil || log == nil || m.TenantID == "" || !usesOrganizationAccount(m.Kind) {
		return SystemAccount(), "", nil
	}
	chosen, err := log.store.GetOrganizationEmail(ctx, m.TenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SystemAccount(), "", nil
	}
	if err != nil {
		return Account{}, "", fmt.Errorf("%w: %w", ErrAccountUnavailable, err)
	}
	if !chosen.ConnectionID.Valid {
		return SystemAccount(), chosen.ReplyTo.String, nil
	}
	id := chosen.ConnectionID.String
	a, err := (*accounts)(ctx, m.TenantID, id)
	a.Ref = id
	if err != nil {
		return a, "", fmt.Errorf("%w: %w", ErrAccountUnavailable, err)
	}
	return a, chosen.ReplyTo.String, nil
}

// usesOrganizationAccount keeps the emails that give access to an account on
// the platform's sender: whoever runs the organization's server could read
// their link, and a broken server would lock out the people who can repair it.
// An allowlist for core.*, so that a new kind is safe until somebody decides.
func usesOrganizationAccount(kind string) bool {
	switch kind {
	case "core.tenant_invitation", "core.membership_added":
		return true
	}
	return !strings.HasPrefix(kind, "core.")
}
