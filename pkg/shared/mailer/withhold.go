package mailer

import (
	"context"
	"errors"
	"slices"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// KindSenderAlert tells operators what happens to the platform's sender; it
// leaves even when that sender is stopped.
const KindSenderAlert = "core.mail_sender_alert"

// ErrSenderStopped is an email that did not leave because the platform's sender
// is stopped for addresses nobody confirmed (office#504).
var ErrSenderStopped = errors.New("our email is stopped for addresses nobody confirmed yet")

// withhold takes out the recipients that must not be written to now, records
// them, and says why. A check that fails lets the email leave.
func withhold(ctx context.Context, a Account, m Message) (Message, error) {
	l := installed.Load()
	if l == nil {
		return m, nil
	}
	addresses := make([]string, 0, len(m.To)+len(m.Cc)+len(m.Bcc))
	for _, r := range recipients(m) {
		addresses = append(addresses, NormalizeAddress(r.address))
	}
	stopped, err := l.stoppedFor(ctx, a, m.Kind, addresses)
	if err != nil {
		logger := util.GetLoggerFromCtx(ctx)
		logger.Err(err).Str("kind", m.Kind).Msg("mailer: could not check the sender, sending")
		return m, nil
	}
	if len(stopped) == 0 {
		return m, nil
	}

	var out []recipient
	for _, r := range recipients(m) {
		if slices.Contains(stopped, NormalizeAddress(r.address)) {
			out = append(out, r)
		}
	}
	recordOutcome(ctx, a, m, out, "", outcome{status: StatusSuppressed, errorClass: "sender_stopped"})

	keep := func(in []string) []string {
		return slices.DeleteFunc(slices.Clone(in), func(s string) bool { return slices.Contains(stopped, NormalizeAddress(s)) })
	}
	m.To, m.Cc, m.Bcc = keep(m.To), keep(m.Cc), keep(m.Bcc)
	if len(m.To) == 0 {
		m.To, m.Cc = m.Cc, nil
	}
	return m, ErrSenderStopped
}

// stoppedFor returns the addresses the stopped platform sender may not write to.
func (l *deliveryLog) stoppedFor(ctx context.Context, a Account, kind string, addresses []string) ([]string, error) {
	if a.Ref != SystemRef || kind == KindSenderAlert {
		return nil, nil
	}
	sender, err := l.store.GetMailSender(ctx)
	if err != nil || !sender.StoppedAt.Valid {
		return nil, err
	}
	confirmed, err := l.store.ListConfirmedAddresses(ctx, repository.ListConfirmedAddressesParams{
		Addresses: addresses, TrackedSince: db.LastSeenTrackedSince,
	})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(addresses), func(s string) bool { return slices.Contains(confirmed, s) }), nil
}
