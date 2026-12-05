package service

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"html/template"
	"math/big"
	netmail "net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/activity"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

const (
	organizationEmailCodeLife = time.Hour
	organizationEmailAttempts = 5
	organizationEmailTests    = 5 // an hour
	organizationEmailMostADay = 1_000_000
)

// OrganizationEmailRefusal is a change that was not made, in words an
// administrator can act on.
type OrganizationEmailRefusal struct {
	Code  string
	Words string
	// Answer is what the mail server said.
	Answer       string
	AttemptsLeft int
}

func (e *OrganizationEmailRefusal) Error() string { return e.Words }

func refused(code, words string) *OrganizationEmailRefusal {
	return &OrganizationEmailRefusal{Code: code, Words: words}
}

// OrganizationEmailService is the account an organization's email leaves by
// (office#493). An account is used only once the code sent through it is typed.
type OrganizationEmailService struct {
	store *db.Store
	now   func() time.Time
}

func NewOrganizationEmailService(store *db.Store) *OrganizationEmailService {
	return &OrganizationEmailService{store: store, now: time.Now}
}

// OrganizationSender is an account as it is shown: never its password.
type OrganizationSender struct {
	ConnectionID string
	Owned        bool
	// Since is nil for an account waiting for its code.
	Since *time.Time
	// Account is nil when the connection cannot be read.
	Account *mailer.Account
}

// OrganizationEmail is the settings of one organization.
type OrganizationEmail struct {
	Current     *OrganizationSender
	Pending     *OrganizationSender
	SentTo      string
	ExpiresAt   time.Time
	ReplyTo     string
	Connections []mailer.Connection
	DNS         *mailer.DomainRecords
	// Health is nil with the platform's sender.
	Health *OrganizationEmailHealth
	// DailyMax is 0 without a limit. SentToday is of the organization's own account.
	DailyMax, SentToday int
	// AccountEmails sends the account emails of members in this organization
	// only by its server too (office#523). Required is the platform asking every
	// organization to send by its own server (office#522).
	AccountEmails, Required bool
}

// OrganizationEmailHealth is whether the organization's own account sends.
type OrganizationEmailHealth struct {
	Failing bool
	// Since, Error and Answer are of the refusals since an email last left.
	Since         *time.Time
	Error, Answer string
	NotSent       int
}

func healthOf(row repository.CoreOrganizationEmail) *OrganizationEmailHealth {
	if !row.ConnectionID.Valid {
		return nil
	}
	out := &OrganizationEmailHealth{
		Failing: row.Strikes >= mailer.FailingStrikes,
		Error:   row.LastError.String, Answer: row.LastAnswer.String, NotSent: int(row.NotSent),
	}
	if row.FailingSince.Valid {
		out.Since = &row.FailingSince.Time
	}
	return out
}

// Get reads the settings.
func (s *OrganizationEmailService) Get(ctx context.Context, tenantID string) (OrganizationEmail, error) {
	var out OrganizationEmail
	row, err := s.store.GetOrganizationEmail(ctx, tenantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("organization email: %w", err)
	}
	out.ReplyTo, out.Health = row.ReplyTo.String, healthOf(row)
	out.DailyMax = int(row.DailyMax.Int32)
	out.AccountEmails, out.Required = row.AccountEmails, mailer.OrganizationServerRequired(ctx)
	if mailer.SameDay(row.SentOn, mailer.Day(s.now())) {
		out.SentToday = int(row.SentToday)
	}
	if out.Current = sender(ctx, row, row.ConnectionID); out.Current != nil && row.ConfirmedAt.Valid {
		out.Current.Since = &row.ConfirmedAt.Time
	}
	if row.PendingExpiresAt.Time.After(s.now()) {
		out.Pending, out.ExpiresAt = sender(ctx, row, row.PendingID), row.PendingExpiresAt.Time
		// An administrator whose account is gone leaves no address.
		if out.SentTo, err = s.store.GetUserAddress(ctx, row.UpdatedBy); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, fmt.Errorf("organization email: %w", err)
		}
	}

	if store := mailer.RegisteredConnections(); store != nil {
		all, err := store.List(ctx, tenantID)
		if err != nil {
			return out, fmt.Errorf("organization email: %w", err)
		}
		out.Connections = slices.DeleteFunc(all, func(c mailer.Connection) bool { return slices.Contains(row.OwnedIds, c.ID) })
	}

	shown := out.Pending
	if shown == nil {
		shown = out.Current
	}
	if shown != nil && shown.Account != nil {
		from := mailer.NormalizeAddress(shown.Account.From)
		if records, err := mailer.LookupDomainRecords(ctx, from[strings.LastIndex(from, "@")+1:]); err == nil {
			out.DNS = &records
		}
	}
	return out, nil
}

func sender(ctx context.Context, row repository.CoreOrganizationEmail, id pgtype.Text) *OrganizationSender {
	if !id.Valid {
		return nil
	}
	out := &OrganizationSender{ConnectionID: id.String, Owned: slices.Contains(row.OwnedIds, id.String)}
	if a, err := account(ctx, row.TenantID, id.String); err == nil {
		out.Account = &a
	} else {
		logger := util.GetLoggerFromCtx(ctx)
		logger.Err(err).Str("connection", id.String).Msg("organization email: the account cannot be read")
	}
	return out
}

func account(ctx context.Context, tenantID, id string) (mailer.Account, error) {
	store := mailer.RegisteredConnections()
	if store == nil {
		return mailer.Account{}, mailer.ErrNoConnection
	}
	return store.Account(ctx, tenantID, id)
}

// SetReplyTo changes where answers go, and nothing else.
func (s *OrganizationEmailService) SetReplyTo(ctx context.Context, tenantID, userID, replyTo string) error {
	replyTo, err := validReplyTo(replyTo)
	if err != nil {
		return err
	}
	return s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		return setReplyTo(ctx, tx, row, replyTo)
	})
}

func setReplyTo(ctx context.Context, tx pgx.Tx, row *repository.CoreOrganizationEmail, replyTo string) error {
	if row.ReplyTo.String == replyTo {
		return nil
	}
	changes := map[string][2]any{"replyTo": {row.ReplyTo.String, replyTo}}
	row.ReplyTo = nullText(replyTo)
	return recordOrganizationEmail(ctx, tx, row.TenantID, "reply_to_changed", changes)
}

// SetDailyMax limits how many emails a day leave by the organization's own
// account; 0 removes the limit.
func (s *OrganizationEmailService) SetDailyMax(ctx context.Context, tenantID, userID string, limit int) error {
	if limit < 0 || limit > organizationEmailMostADay {
		return refused("daily_max_invalid", "Give a number of emails from 1 to 1,000,000, or nothing for no limit.")
	}
	return s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		if !row.ConnectionID.Valid {
			return refused("daily_max_platform", "A daily limit needs your own mail server.")
		}
		if int(row.DailyMax.Int32) == limit {
			return nil
		}
		changes := map[string][2]any{"dailyMax": {row.DailyMax.Int32, limit}}
		row.DailyMax = pgtype.Int4{Int32: int32(limit), Valid: limit > 0}
		return recordOrganizationEmail(ctx, tx, tenantID, "daily_max_changed", changes)
	})
}

// SetAccountEmails has members' account emails leave by the organization's
// server too, for people in this organization only (office#523).
func (s *OrganizationEmailService) SetAccountEmails(ctx context.Context, tenantID, userID string, on bool) error {
	return s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		if row.AccountEmails == on {
			return nil
		}
		changes := map[string][2]any{"accountEmails": {row.AccountEmails, on}}
		row.AccountEmails = on
		return recordOrganizationEmail(ctx, tx, tenantID, "account_emails_changed", changes)
	})
}

func validReplyTo(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s != "" && !isAddress(s) {
		return "", refused("reply_to_invalid", "The reply address is not an email address.")
	}
	return s, nil
}

// TestConnection tries an account the organization already has.
func (s *OrganizationEmailService) TestConnection(ctx context.Context, tenantID, userID, connectionID string, replyTo *string) error {
	a, err := account(ctx, tenantID, connectionID)
	if errors.Is(err, mailer.ErrNoConnection) {
		return refused("connection_unknown", "This connection no longer exists. Choose another one.")
	}
	if errors.Is(err, mailer.ErrSignInAgain) {
		return refused("sign_in_again", "This mailbox must be connected again. Open it in Connections and select Connect.")
	}
	if errors.Is(err, mailer.ErrSignInUnavailable) {
		return refused("connection", "The mail provider's sign-in did not answer. Try again in a moment.")
	}
	if err != nil {
		return &OrganizationEmailRefusal{Code: "account_unavailable", Words: "The password of this connection cannot be read. Give it again in Connections."}
	}
	return s.test(ctx, tenantID, userID, a, connectionID, replyTo)
}

// TestServer tries a server given in the page. An empty password keeps the one
// in use or waiting, and only for the host and user name it was given for.
func (s *OrganizationEmailService) TestServer(ctx context.Context, tenantID, userID string, a mailer.Account, replyTo *string) error {
	a.Host, a.Username = strings.TrimSpace(a.Host), strings.TrimSpace(a.Username)
	a.From, a.FromName = strings.TrimSpace(a.From), strings.TrimSpace(a.FromName)
	a.ImplicitTLS = a.Port == 465
	switch {
	case a.Host == "" || a.Port < 1 || a.Port > 65535:
		return refused("host_invalid", "Give the server's name and its port, such as smtp.example.com and 587.")
	case a.Username == "":
		return refused("username_required", "Give the user name of the mail server.")
	case !isAddress(a.From):
		return refused("from_invalid", "The sender is not an email address.")
	}
	if a.Password == "" {
		password, err := s.keptPassword(ctx, tenantID, a)
		if err != nil {
			return err
		}
		if a.Password = password; password == "" {
			return refused("password_required", "Give the password again: the server or the user name changed.")
		}
	}
	return s.test(ctx, tenantID, userID, a, "", replyTo)
}

func (s *OrganizationEmailService) keptPassword(ctx context.Context, tenantID string, a mailer.Account) (string, error) {
	row, err := s.store.GetOrganizationEmail(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("organization email: %w", err)
	}
	for _, id := range []pgtype.Text{row.PendingID, row.ConnectionID} {
		if !id.Valid {
			continue
		}
		kept, err := account(ctx, tenantID, id.String)
		if err == nil && strings.EqualFold(kept.Host, a.Host) && kept.Username == a.Username {
			return kept.Password, nil
		}
	}
	return "", nil
}

// test sends a code through a, then has it wait for that code. connectionID is
// empty for a server given in the page, stored once it took the email.
func (s *OrganizationEmailService) test(ctx context.Context, tenantID, userID string, a mailer.Account, connectionID string, replyTo *string) error {
	if replyTo != nil {
		valid, err := validReplyTo(*replyTo)
		if err != nil {
			return err
		}
		replyTo = &valid
	}
	store := mailer.RegisteredConnections()
	if store == nil {
		return refused("not_configured", "This installation cannot keep an organization's mail server.")
	}
	to, err := s.store.GetUserAddress(ctx, userID)
	if err != nil {
		return fmt.Errorf("organization email: the tester's address: %w", err)
	}
	if err := s.claimTest(ctx, tenantID, userID); err != nil {
		return err
	}

	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return fmt.Errorf("organization email: %w", err)
	}
	code := fmt.Sprintf("%06d", n)
	if err := sendCode(ctx, a, tenantID, to, code); err != nil {
		return testRefusal(err)
	}

	owned := connectionID == ""
	if owned {
		if connectionID, err = store.Create(ctx, tenantID, userID, a); err != nil {
			return fmt.Errorf("organization email: %w", err)
		}
	}
	hash, err := codeHash(tenantID, connectionID, code)
	if err != nil {
		return err
	}
	return s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		row.PendingID, row.PendingCodeHmac = nullText(connectionID), hash
		row.PendingExpiresAt = pgtype.Timestamptz{Time: s.now().Add(organizationEmailCodeLife), Valid: true}
		row.PendingAttempts, row.UpdatedBy = 0, userID
		if owned {
			row.OwnedIds = append(row.OwnedIds, connectionID)
		}
		if replyTo != nil {
			if err := setReplyTo(ctx, tx, row, *replyTo); err != nil {
				return err
			}
		}
		return recordOrganizationEmail(ctx, tx, tenantID, "tested", map[string][2]any{"host": {nil, a.Host}, "from": {nil, a.From}})
	})
}

// claimTest counts the test before it leaves: a refused one costs as much.
func (s *OrganizationEmailService) claimTest(ctx context.Context, tenantID, userID string) error {
	return s.change(ctx, tenantID, userID, func(_ pgx.Tx, row *repository.CoreOrganizationEmail) error {
		if s.now().Sub(row.TestsSince.Time) >= time.Hour {
			row.TestsSince, row.TestsSent = pgtype.Timestamptz{Time: s.now(), Valid: true}, 0
		}
		if row.TestsSent >= organizationEmailTests {
			left := row.TestsSince.Time.Add(time.Hour).Sub(s.now())
			return refused("too_many_tests", fmt.Sprintf("Five tests were sent in the last hour. Try again in %d minutes.", int(left.Minutes())+1))
		}
		row.TestsSent++
		return nil
	})
}

var testWords = map[string]string{
	"auth":               "The server refused the user name or the password.",
	"dial":               "The server cannot be reached. Check its name and its port.",
	"host_refused":       "This server is on a private network, which is not allowed here.",
	"timeout":            "The server did not answer in time. Check its name and its port.",
	"tls":                "The server offers no secure connection on this port. Try 587 or 465.",
	"sender_rejected":    "The server does not let this user name send from this address.",
	"recipient_rejected": "The server refused to write to your own address.",
	"message_rejected":   "The server refused the message.",
	"bounced":            "Your own address bounced earlier today. Try again tomorrow, or from another administrator's account.",
}

func testRefusal(err error) error {
	class, answer := mailer.Refusal(err)
	words := testWords[class]
	if words == "" {
		words = "The connection to the server failed. Check its name, its port and the password."
	}
	return &OrganizationEmailRefusal{Code: class, Words: words, Answer: answer}
}

var codeEmail = template.Must(template.New("code").Parse(`<p>Your mail server works: this email left through it.</p>
<p>Type this code in <b>Organization email</b> to use it for your organization's email:</p>
<p style="font-size:28px;letter-spacing:4px"><b>{{.}}</b></p>
<p>It is valid for 1 hour. If you did not ask for it, ignore this email: nothing changes.</p>`))

func sendCode(ctx context.Context, a mailer.Account, tenantID, to, code string) error {
	var body strings.Builder
	if err := codeEmail.Execute(&body, code); err != nil {
		return err
	}
	return mailer.Send(ctx, a, mailer.Message{
		Kind: mailer.KindOrganizationEmailTest, TenantID: tenantID, To: []string{to},
		Subject: code + " is your code for your organization's email", Body: body.String(), HTML: true,
	})
}

func codeHash(tenantID, connectionID, code string) ([]byte, error) {
	key, err := config.MailRecipientKey()
	if err != nil {
		return nil, fmt.Errorf("organization email: %w", err)
	}
	return util.KeyedHash(key, tenantID, "organization-email-code", connectionID+"\x00"+code)
}

// Confirm uses the account waiting for this code.
func (s *OrganizationEmailService) Confirm(ctx context.Context, tenantID, userID, code string) error {
	var wrong *OrganizationEmailRefusal
	err := s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		if !row.PendingID.Valid || !row.PendingExpiresAt.Time.After(s.now()) || row.PendingAttempts >= organizationEmailAttempts {
			return refused("code_expired", "This code is no longer valid. Send another test.")
		}
		hash, err := codeHash(tenantID, row.PendingID.String, strings.Join(strings.Fields(code), ""))
		if err != nil {
			return err
		}
		if subtle.ConstantTimeCompare(hash, row.PendingCodeHmac) != 1 {
			// Not returned from here: the attempt must be kept.
			row.PendingAttempts++
			left := organizationEmailAttempts - int(row.PendingAttempts)
			wrong = &OrganizationEmailRefusal{Code: "code_wrong", Words: "This is not the code we sent.", AttemptsLeft: left}
			if left == 0 {
				wrong = refused("code_expired", "Five wrong codes. Send another test.")
			}
			return nil
		}
		if err := forgetHealth(ctx, tx, *row); err != nil {
			return err
		}
		// Workflows and agents may have sent by it already.
		if row.SentToday, err = mailer.SentToday(ctx, repository.New(tx), tenantID, row.PendingID.String, s.now()); err != nil {
			return fmt.Errorf("organization email: %w", err)
		}
		row.SentOn = mailer.Day(s.now())
		changes := map[string][2]any{"connection": {row.ConnectionID.String, row.PendingID.String}}
		row.ConnectionID, row.ConfirmedAt = row.PendingID, pgtype.Timestamptz{Time: s.now(), Valid: true}
		clearPending(row)
		return recordOrganizationEmail(ctx, tx, tenantID, "changed", changes)
	})
	if err != nil {
		return err
	}
	if wrong != nil {
		return wrong
	}
	return nil
}

// Reset goes back to the platform's sender. The reply address stays: it is
// used with either.
func (s *OrganizationEmailService) Reset(ctx context.Context, tenantID, userID string) error {
	return s.change(ctx, tenantID, userID, func(tx pgx.Tx, row *repository.CoreOrganizationEmail) error {
		if !row.ConnectionID.Valid && !row.PendingID.Valid {
			return nil
		}
		if err := forgetHealth(ctx, tx, *row); err != nil {
			return err
		}
		changes := map[string][2]any{"connection": {row.ConnectionID.String, nil}}
		row.ConnectionID, row.ConfirmedAt, row.DailyMax = pgtype.Text{}, pgtype.Timestamptz{}, pgtype.Int4{}
		clearPending(row)
		return recordOrganizationEmail(ctx, tx, tenantID, "removed", changes)
	})
}

// forgetHealth drops what the account that is no longer used did.
func forgetHealth(ctx context.Context, tx pgx.Tx, row repository.CoreOrganizationEmail) error {
	return repository.New(tx).OrganizationEmailWorks(ctx, repository.OrganizationEmailWorksParams{
		TenantID: row.TenantID, ConnectionID: row.ConnectionID.String,
	})
}

func clearPending(row *repository.CoreOrganizationEmail) {
	row.PendingID, row.PendingCodeHmac, row.PendingExpiresAt, row.PendingAttempts = pgtype.Text{}, nil, pgtype.Timestamptz{}, 0
}

// change edits the organization's row under a lock, then deletes the
// connections the page made and no longer uses.
func (s *OrganizationEmailService) change(ctx context.Context, tenantID, userID string, edit func(pgx.Tx, *repository.CoreOrganizationEmail) error) error {
	tx, err := s.store.ConnPool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("organization email: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.store.Queries.WithTx(tx)
	row, err := q.LockOrganizationEmail(ctx, repository.LockOrganizationEmailParams{TenantID: tenantID, UpdatedBy: userID})
	if err != nil {
		return fmt.Errorf("organization email: %w", err)
	}
	if err := edit(tx, &row); err != nil {
		return err
	}
	if err := q.SaveOrganizationEmail(ctx, repository.SaveOrganizationEmailParams{
		TenantID: tenantID, ConnectionID: row.ConnectionID, PendingID: row.PendingID, PendingCodeHmac: row.PendingCodeHmac,
		PendingExpiresAt: row.PendingExpiresAt, PendingAttempts: row.PendingAttempts, OwnedIds: row.OwnedIds,
		ReplyTo: row.ReplyTo, ConfirmedAt: row.ConfirmedAt, TestsSince: row.TestsSince, TestsSent: row.TestsSent, UpdatedBy: row.UpdatedBy,
		DailyMax: row.DailyMax, SentOn: row.SentOn, SentToday: row.SentToday, AccountEmails: row.AccountEmails,
	}); err != nil {
		return fmt.Errorf("organization email: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("organization email: %w", err)
	}
	s.deleteUnused(ctx, row)
	return nil
}

// deleteUnused leaves a connection it could not delete in owned_ids, for the
// next change to try again.
func (s *OrganizationEmailService) deleteUnused(ctx context.Context, row repository.CoreOrganizationEmail) {
	store := mailer.RegisteredConnections()
	if store == nil {
		return
	}
	for _, id := range row.OwnedIds {
		if id == row.ConnectionID.String || id == row.PendingID.String {
			continue
		}
		err := store.Delete(ctx, row.TenantID, id)
		if err == nil {
			err = s.store.ForgetOwnedConnection(ctx, repository.ForgetOwnedConnectionParams{TenantID: row.TenantID, ConnectionID: id})
		}
		if err != nil {
			logger := util.GetLoggerFromCtx(ctx)
			logger.Err(err).Str("connection", id).Msg("organization email: an unused account was not deleted")
		}
	}
}

func recordOrganizationEmail(ctx context.Context, tx pgx.Tx, tenantID, what string, changes map[string][2]any) error {
	return activity.Record(ctx, tx, activity.Event{
		TenantID: tenantID, Action: "organization_email." + what,
		Target: activity.Ref{Kind: "organization_email", ID: tenantID}, Changes: changes,
	})
}

func isAddress(s string) bool {
	a, err := netmail.ParseAddress(s)
	return err == nil && a.Address == s
}

func nullText(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

// OrganizationEmailStatus is what the banner on every admin page says (office#524).
type OrganizationEmailStatus struct {
	// ServerMissing: the platform requires the organization's own server and it has none.
	ServerMissing bool
	NotSent       int
	Since         *time.Time
}

// Status reads it.
func (s *OrganizationEmailService) Status(ctx context.Context, tenantID string) (OrganizationEmailStatus, error) {
	var out OrganizationEmailStatus
	if !mailer.OrganizationServerRequired(ctx) {
		return out, nil
	}
	row, err := s.store.GetOrganizationEmail(ctx, tenantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("organization email: %w", err)
	}
	if out.ServerMissing = !row.ConnectionID.Valid; !out.ServerMissing {
		return out, nil
	}
	unsent, err := s.store.CountUnsentForNoMailServer(ctx, tenantID)
	if err != nil {
		return out, fmt.Errorf("organization email: %w", err)
	}
	if out.NotSent = int(unsent.NotSent); out.NotSent > 0 {
		out.Since = &unsent.Since
	}
	return out, nil
}
