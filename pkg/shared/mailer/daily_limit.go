package mailer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// KindOrganizationEmailLimit tells an organization's administrators that their
// daily limit is reached (office#502). It leaves by the platform.
const KindOrganizationEmailLimit = "core.organization_email_limit"

// ErrDailyLimit is an email that did not leave because the organization's own
// account has sent what it may today; the error is a *DailyLimitError.
var ErrDailyLimit = errors.New("the daily limit is reached")

// DailyLimitError says which limit.
type DailyLimitError struct{ Max int }

func (e *DailyLimitError) Error() string {
	return fmt.Sprintf("not sent: your organization's daily limit of %d emails is reached", e.Max)
}

func (e *DailyLimitError) Is(target error) bool { return target == ErrDailyLimit }

// Day is the day a daily limit counts, in UTC.
func Day(t time.Time) pgtype.Date {
	return pgtype.Date{Time: t.UTC().Truncate(24 * time.Hour), Valid: true}
}

// SameDay reports whether a stored day is that one.
func SameDay(stored, day pgtype.Date) bool { return stored.Valid && stored.Time.Equal(day.Time) }

// reserve counts an email before it leaves by an organization's own account,
// and refuses it above the daily limit. undo takes it back, for an email the
// server did not take. A check that fails lets the email leave.
func reserve(ctx context.Context, a Account, m Message) (undo func(), err error) {
	undo = func() {}
	l := installed.Load()
	if l == nil || a.Ref == "" || a.Ref == SystemRef || m.TenantID == "" {
		return undo, nil
	}
	logger := util.GetLoggerFromCtx(ctx)
	n, today := int32(len(recipients(m))), Day(l.now())
	tell, err := l.reserve(ctx, a, m, n, today)
	var limit *DailyLimitError
	if errors.As(err, &limit) {
		if tell {
			l.tellLimit(ctx, m.TenantID, m.Kind, limit)
		}
		return undo, limit
	}
	if err != nil {
		logger.Err(err).Str("connection", a.Ref).Msg("mailer: could not count towards the daily limit, sending")
		return undo, nil
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := l.store.ReleaseOrganizationEmails(ctx, repository.ReleaseOrganizationEmailsParams{
			TenantID: m.TenantID, ConnectionID: a.Ref, Released: n, Today: today,
		}); err != nil {
			logger.Err(err).Str("connection", a.Ref).Msg("mailer: an email that did not leave still counts towards the daily limit")
		}
	}, nil
}

func (l *deliveryLog) reserve(ctx context.Context, a Account, m Message, n int32, today pgtype.Date) (tell bool, err error) {
	var over error
	err = pgx.BeginFunc(ctx, l.store.ConnPool, func(tx pgx.Tx) error {
		q := l.store.Queries.WithTx(tx)
		rows, err := q.LockOrganizationEmailAccount(ctx, repository.LockOrganizationEmailAccountParams{TenantID: m.TenantID, ConnectionID: a.Ref})
		if err != nil || len(rows) == 0 {
			return err
		}
		sent, limit, told := tally(rows, today)
		// An administrator repairs the settings whatever the count.
		if limit > 0 && sent+n > limit && m.Kind != KindOrganizationEmailTest {
			over = &DailyLimitError{Max: int(limit)}
			tell, told, n = !told.Valid, today, 0
		}
		return q.CountOrganizationEmails(ctx, repository.CountOrganizationEmailsParams{
			TenantID: m.TenantID, ConnectionID: a.Ref, Today: today, SentToday: sent + n, LimitToldOn: told,
		})
	})
	if err != nil {
		return false, err
	}
	return tell, over
}

// tally is what an account sent today, its limit (0 for none) and whether its
// administrators were told. Two products may use one account: they share its
// count, and the lower of their limits.
func tally(rows []repository.LockOrganizationEmailAccountRow, today pgtype.Date) (sent, limit int32, told pgtype.Date) {
	for _, r := range rows {
		if SameDay(r.SentOn, today) {
			sent = max(sent, r.SentToday)
		}
		if r.DailyMax.Valid && (limit == 0 || r.DailyMax.Int32 < limit) {
			limit = r.DailyMax.Int32
		}
		if SameDay(r.LimitToldOn, today) {
			told = today
		}
	}
	return sent, limit, told
}

func (l *deliveryLog) tellLimit(ctx context.Context, tenantID, kind string, limit *DailyLimitError) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	err := l.tellAdministrators(ctx, tenantID, notice{
		Kind: KindOrganizationEmailLimit, Scope: ScopeOf(kind),
		Subject: "Your organization's daily limit of emails is reached",
		Title:   fmt.Sprintf("Your organization's daily limit of %d emails is reached.", limit.Max),
		Then: "Nothing else leaves by your mail server until midnight UTC, and what is refused today is not sent later by itself. " +
			"Password and sign-in emails still leave. You can raise the limit in Organization email, if your mail provider allows it.",
	})
	if err != nil {
		logger := util.GetLoggerFromCtx(ctx)
		logger.Err(err).Msg("mailer: the administrators were not told of the daily limit")
	}
}

// SentToday is how many recipients an account wrote to since midnight UTC.
func SentToday(ctx context.Context, q *repository.Queries, tenantID, account string, now time.Time) (int32, error) {
	n, err := q.CountEmailsByAccount(ctx, repository.CountEmailsByAccountParams{TenantID: tenantID, Account: account, Since: Day(now).Time})
	return int32(n), err
}
