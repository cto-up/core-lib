package mailer

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// KindSenderAlert tells operators what happens to the platform's sender; it
// leaves even when that sender is stopped.
const KindSenderAlert = "core.mail_sender_alert"

// KindOrganizationEmailTest carries the code that proves an organization's own
// account delivers (office#493).
const KindOrganizationEmailTest = "core.organization_email_test"

// requestedKinds are the emails a person asks for themselves. They reach an
// address that is held back: once a day after a bounce, since the mailbox may
// exist again.
var requestedKinds = []string{"core.password_reset", "core.magic_link", "core.email_verification", "core.signup_attempt", KindOrganizationEmailTest}

// ErrSenderStopped is an email that did not leave because the platform's sender
// is stopped for addresses nobody confirmed (office#504).
var ErrSenderStopped = errors.New("our email is stopped for addresses nobody confirmed yet")

// ErrSuppressed is an email that did not leave because of its address; the
// error is a *SuppressedError.
var ErrSuppressed = errors.New("not sent")

// SuppressedError says why an address is not written to (office#505).
type SuppressedError struct {
	// Reason is StatusBounced or StatusComplained.
	Reason string
	Since  time.Time
}

func (e *SuppressedError) Error() string {
	day := e.Since.Format("2 January 2006")
	if e.Reason == StatusComplained {
		return "not sent: this person reported our email as spam on " + day
	}
	return "not sent: this address bounced on " + day
}

func (e *SuppressedError) Is(target error) bool { return target == ErrSuppressed }

// holds are the addresses that must not be written to now, and why.
type holds map[string]error

// withhold takes out the recipients that must not be written to now, records
// them, and says why. A check that fails lets the email leave.
func withhold(ctx context.Context, a Account, m Message) (Message, error) {
	l := installed.Load()
	if l == nil {
		return m, nil
	}
	held, err := l.held(ctx, a, m)
	if err != nil {
		logger := util.GetLoggerFromCtx(ctx)
		logger.Err(err).Str("kind", m.Kind).Msg("mailer: could not check the recipients, sending")
		return m, nil
	}
	if len(held) == 0 {
		return m, nil
	}

	var why error
	for _, r := range recipients(m) {
		reason := held[NormalizeAddress(r.address)]
		if reason == nil {
			continue
		}
		if why == nil {
			why = reason
		}
		recordOutcome(ctx, a, m, []recipient{r}, "", suppressedOutcome(reason))
	}

	keep := func(in []string) []string {
		return slices.DeleteFunc(slices.Clone(in), func(s string) bool { return held[NormalizeAddress(s)] != nil })
	}
	m.To, m.Cc, m.Bcc = keep(m.To), keep(m.Cc), keep(m.Bcc)
	if len(m.To) == 0 {
		m.To, m.Cc = m.Cc, nil
	}
	return m, why
}

func suppressedOutcome(reason error) outcome {
	var s *SuppressedError
	if errors.As(reason, &s) {
		return outcome{status: StatusSuppressed, errorClass: s.Reason, since: s.Since}
	}
	if errors.Is(reason, ErrDailyLimit) {
		return outcome{status: StatusSuppressed, errorClass: "daily_limit"}
	}
	return outcome{status: StatusSuppressed, errorClass: "sender_stopped"}
}

func (l *deliveryLog) held(ctx context.Context, a Account, m Message) (holds, error) {
	out := holds{}
	if err := l.holdSuppressed(ctx, m, out); err != nil {
		return nil, err
	}
	if a.Ref == SystemRef && m.Kind != KindSenderAlert {
		if err := l.holdUnconfirmed(ctx, m, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// holdSuppressed holds the addresses that bounced in this organization, and
// those whose owner reported spam to any.
func (l *deliveryLog) holdSuppressed(ctx context.Context, m Message, out holds) error {
	byHMAC := map[string]string{}
	var own, platform [][]byte
	for _, r := range recipients(m) {
		for _, tenantID := range []string{m.TenantID, ""} {
			mac, err := recipientHMAC(l.key, tenantID, r.address)
			if err != nil {
				return err
			}
			byHMAC[string(mac)] = NormalizeAddress(r.address)
			if tenantID == "" {
				platform = append(platform, mac)
			} else {
				own = append(own, mac)
			}
		}
	}
	rows, err := l.store.ListEmailSuppressions(ctx, repository.ListEmailSuppressionsParams{
		TenantID: m.TenantID, TenantHmacs: own, PlatformHmacs: platform,
	})
	if err != nil {
		return fmt.Errorf("read the suppressed addresses: %w", err)
	}
	requested := slices.Contains(requestedKinds, m.Kind)
	for _, r := range rows {
		if requested {
			if r.Reason == StatusComplained {
				continue
			}
			today, err := l.requestedToday(ctx, m.TenantID, r.RecipientHmac)
			if err != nil {
				return err
			}
			if !today {
				continue
			}
		}
		out[byHMAC[string(r.RecipientHmac)]] = &SuppressedError{Reason: r.Reason, Since: r.Since}
	}
	return nil
}

func (l *deliveryLog) requestedToday(ctx context.Context, tenantID string, mac []byte) (bool, error) {
	n, err := l.store.CountRecentEmailsTo(ctx, repository.CountRecentEmailsToParams{
		TenantID: pgtype.Text{String: tenantID, Valid: tenantID != ""}, RecipientHmac: mac,
		Kinds: requestedKinds, Since: time.Now().Add(-24 * time.Hour),
	})
	if err != nil {
		return false, fmt.Errorf("count the emails asked for: %w", err)
	}
	return n > 0, nil
}

// holdUnconfirmed holds the addresses a stopped platform sender may not write to.
func (l *deliveryLog) holdUnconfirmed(ctx context.Context, m Message, out holds) error {
	sender, err := l.store.GetMailSender(ctx)
	if err != nil || !sender.StoppedAt.Valid {
		return err
	}
	var addresses []string
	for _, r := range recipients(m) {
		addresses = append(addresses, NormalizeAddress(r.address))
	}
	confirmed, err := l.store.ListConfirmedAddresses(ctx, repository.ListConfirmedAddressesParams{
		Addresses: addresses, TrackedSince: db.LastSeenTrackedSince,
	})
	if err != nil {
		return err
	}
	for _, address := range addresses {
		if out[address] == nil && !slices.Contains(confirmed, address) {
			out[address] = ErrSenderStopped
		}
	}
	return nil
}
