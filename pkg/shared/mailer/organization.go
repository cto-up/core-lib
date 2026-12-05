package mailer

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
)

// Connections is where a product keeps its organizations' email_smtp
// connections. core-lib cannot import the store, so the product registers it.
type Connections interface {
	// Account is ErrNoConnection for an id that is not an email account the
	// whole organization may use.
	Account(ctx context.Context, tenantID, id string) (Account, error)
	List(ctx context.Context, tenantID string) ([]Connection, error)
	Create(ctx context.Context, tenantID, userID string, a Account) (id string, err error)
	Delete(ctx context.Context, tenantID, id string) error
}

// Connection is an email account an organization already has.
type Connection struct {
	ID, Name, From string
}

// ErrNoConnection is an id no email account answers to.
var ErrNoConnection = errors.New("there is no such email account")

type connectionsBox struct{ Connections }

var connections atomic.Pointer[connectionsBox]

// RegisterConnections plugs the product's connection store in. Called at boot;
// without it every organization uses the platform's sender.
func RegisterConnections(c Connections) {
	if c == nil {
		connections.Store(nil)
		return
	}
	connections.Store(&connectionsBox{c})
}

// RegisteredConnections is nil when the product has no connection store.
func RegisteredConnections() Connections {
	if box := connections.Load(); box != nil {
		return box.Connections
	}
	return nil
}

// ErrConnectionInUse refuses to delete the account an organization's email
// leaves by.
var ErrConnectionInUse = errors.New("your organization's email leaves by this connection: change it in Organization email first")

// ConnectionInUse reports whether an organization's email leaves by a
// connection, or is about to.
func ConnectionInUse(ctx context.Context, tenantID, id string) (bool, error) {
	log := installed.Load()
	if log == nil {
		return false, nil
	}
	return log.store.ConnectionCarriesOrganizationEmail(ctx, repository.ConnectionCarriesOrganizationEmailParams{TenantID: tenantID, ConnectionID: id})
}

// ErrAccountUnavailable is an organization's account that cannot be read.
var ErrAccountUnavailable = errors.New("the organization's email account cannot be read")

// ErrOrganizationAccount is an email that did not leave because of the
// organization's own account, whatever was wrong with it. Two kinds of
// agent-lib's send themselves by the platform on it; nothing else does.
var ErrOrganizationAccount = errors.New("the organization's email account did not send it")

// ErrNoOrganizationServer is an organization's email that does not leave: the
// platform requires its own server (OrganizationServerRequired) and it has none.
var ErrNoOrganizationServer = errors.New("your organization has no mail server, and the platform requires one")

// OrganizationServerRequiredConfig is the global setting that stops the
// platform's sender from carrying organizations' email (office#522).
const OrganizationServerRequiredConfig = "core.mail.organization_server_required"

// OrganizationServerRequired reports whether every organization's email must
// leave by its own server. Only a product with a connection store can honour it.
func OrganizationServerRequired(ctx context.Context) bool {
	log := installed.Load()
	if log == nil || RegisteredConnections() == nil {
		return false
	}
	cfg, err := log.store.GetGlobalConfigByName(ctx, OrganizationServerRequiredConfig)
	return err == nil && strings.EqualFold(strings.TrimSpace(cfg.Value.String), "true")
}

// OrganizationFrom is the address an organization's email leaves from by its
// own confirmed server, "" for none: for a super-admin's list (office#524).
func OrganizationFrom(ctx context.Context, tenantID string) string {
	accounts, log := RegisteredConnections(), installed.Load()
	if accounts == nil || log == nil {
		return ""
	}
	chosen, err := log.store.GetOrganizationEmail(ctx, tenantID)
	if err != nil || !chosen.ConnectionID.Valid {
		return ""
	}
	a, err := accounts.Account(ctx, tenantID, chosen.ConnectionID.String)
	if err != nil {
		return ""
	}
	return a.From
}

// SendSystem delivers a message the product writes, by the organization's own
// account when it chose one (ADR 108), and by the platform's otherwise.
//
// It never falls back from the one to the other: an organization may have
// chosen its server so that its email does not pass through ours.
func SendSystem(ctx context.Context, m Message) error {
	a, replyTo, err := systemSender(ctx, m)
	if err != nil {
		record(ctx, a, m, "", err, false)
		return fmt.Errorf("%w: %w", ErrOrganizationAccount, err)
	}
	if m.ReplyTo == "" && m.Author.Address == "" {
		m.ReplyTo = replyTo
	}
	if a.Ref == SystemRef {
		if m.PlatformFrom != "" {
			a.From = m.PlatformFrom
		}
		m.Subject = namingTheOrganization(ctx, m)
		return Send(ctx, a, m)
	}
	err = Send(ctx, a, m)
	if err == nil || errors.Is(err, ErrSuppressed) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrOrganizationAccount, err)
}

// namingTheOrganization is the subject of an email about a login that the
// platform sends for an organization, with that organization's name, so that a
// member whose organization's other emails come from its own address knows
// whom this one is for (office#523).
func namingTheOrganization(ctx context.Context, m Message) string {
	log := installed.Load()
	if log == nil || m.TenantID == "" || !aboutALogin(m.Kind) || m.Kind == signupAttempt {
		return m.Subject
	}
	t, err := log.store.GetTenantByTenantID(ctx, m.TenantID)
	if err != nil || t.Name == "" || strings.Contains(m.Subject, t.Name) {
		return m.Subject
	}
	return m.Subject + " (" + t.Name + ")"
}

// SystemSender is whom SendSystem sends an organization's email of that kind
// from, for a product that writes the address elsewhere too.
func SystemSender(ctx context.Context, tenantID, kind string) (mail.Address, error) {
	a, _, err := systemSender(ctx, Message{TenantID: tenantID, Kind: kind})
	return mail.Address{Name: a.FromName, Address: a.From}, err
}

// CanSendSystem reports whether SendSystem has a server for that kind of email:
// the organization's own, or the platform's.
func CanSendSystem(ctx context.Context, tenantID, kind string) bool {
	a, _, err := systemSender(ctx, Message{TenantID: tenantID, Kind: kind})
	return err == nil && a.Host != ""
}

func systemSender(ctx context.Context, m Message) (Account, string, error) {
	accounts, log := RegisteredConnections(), installed.Load()
	if accounts == nil || log == nil || m.TenantID == "" || m.Kind == signupAttempt {
		return SystemAccount(), "", nil
	}
	chosen, err := log.store.GetOrganizationEmail(ctx, m.TenantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Account{}, "", fmt.Errorf("%w: %w", ErrAccountUnavailable, err)
	}
	if aboutALogin(m.Kind) && !(chosen.ConnectionID.Valid && log.forItsMembersOnly(ctx, chosen, m.To)) {
		return SystemAccount(), "", nil
	}
	if !chosen.ConnectionID.Valid {
		return withoutServer(ctx, m, chosen.ReplyTo.String)
	}
	id := chosen.ConnectionID.String
	a, err := accounts.Account(ctx, m.TenantID, id)
	a.Ref = id
	if err != nil {
		return a, "", fmt.Errorf("%w: %w", ErrAccountUnavailable, err)
	}
	return a, chosen.ReplyTo.String, nil
}

// forItsMembersOnly is an email about a login that may leave by the
// organization's server: it opted in, or the platform requires it, and every
// recipient belongs to this organization and no other, none of them one of its
// administrators (office#523). One login can belong to several organizations,
// and an email about it sent by one organization's server would open the
// others to whoever runs it; an administrator's goes by the platform, so a
// broken server never locks out who repairs it.
func (l *deliveryLog) forItsMembersOnly(ctx context.Context, chosen repository.CoreOrganizationEmail, to []string) bool {
	if len(to) == 0 || !(chosen.AccountEmails || OrganizationServerRequired(ctx)) {
		return false
	}
	emails := make([]string, 0, len(to))
	for _, t := range to {
		if e := strings.ToLower(strings.TrimSpace(t)); !slices.Contains(emails, e) {
			emails = append(emails, e)
		}
	}
	n, err := l.store.CountSoleOrganizationMembers(ctx, repository.CountSoleOrganizationMembersParams{
		TenantID: chosen.TenantID, Emails: emails,
	})
	return err == nil && int(n) == len(emails)
}

// withoutServer is the sender of an organization that has no server of its
// own: the platform's, unless the platform requires one. An invitation still
// leaves by the platform, so that a new administrator can get in and set it up.
func withoutServer(ctx context.Context, m Message, replyTo string) (Account, string, error) {
	if !admits(m.Kind) && OrganizationServerRequired(ctx) {
		return Account{}, "", ErrNoOrganizationServer
	}
	return SystemAccount(), replyTo, nil
}

// admits is an email that lets somebody into an organization.
func admits(kind string) bool {
	return kind == "core.tenant_invitation" || kind == "core.membership_added"
}

// signupAttempt answers whoever typed an address on a sign-up form, who may
// not be a member: it always leaves by the platform.
const signupAttempt = "core.signup_attempt"

// aboutALogin is a core email other than one that lets somebody in: a reset, a
// sign-in link, an address to confirm, an account's warning or closure. The
// rule looks at its recipient, so a core kind added later follows it.
func aboutALogin(kind string) bool {
	return strings.HasPrefix(kind, "core.") && !admits(kind)
}
