package service

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/activity"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// The provider may suspend a sender over 2% hard bounces or 0.2% complaints, so
// the platform's sender warns and stops well before (office#504).
const (
	mailSenderWindow = 7 * 24 * time.Hour
	// Under this many emails a rate means nothing: one bounce of ten is 10%.
	mailSenderRateFrom = 200
	// Enough bounces to stop a sender that writes little.
	mailSenderFewBounces = 5

	warnBounceRate    = 0.01
	stopBounceRate    = 0.015
	stopComplaintRate = 0.001
	// One person's click does not stop everybody's invitations.
	stopComplaints = 2
)

// Why the platform's sender is stopped.
const (
	MailStoppedByBounces    = "bounces"
	MailStoppedByComplaints = "complaints"
	MailStoppedByPerson     = "person"
)

var (
	bouncesTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "email_bounces_total", Help: "Emails the provider reported as hard bounced, by kind.",
	}, []string{"kind"})
	complaintsTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "email_complaints_total", Help: "Emails reported as spam, by kind.",
	}, []string{"kind"})
)

func init() { prometheus.MustRegister(bouncesTotal, complaintsTotal) }

// MailSenderService follows what comes back on the platform's sender, and stops
// it for addresses nobody confirmed before the provider would suspend it.
type MailSenderService struct {
	store *db.Store
	now   func() time.Time
}

func NewMailSenderService(store *db.Store) *MailSenderService {
	return &MailSenderService{store: store, now: time.Now}
}

// MailEvent is what the provider reported about one email.
type MailEvent struct {
	// MessageIDs are the ids it may be known by.
	MessageIDs []string
	Address    string
	// Status is mailer.StatusBounced or mailer.StatusComplained.
	Status string
}

// MailFigures are the last 7 days of the platform's sender.
type MailFigures struct {
	Sent, Bounced, Complained int64
}

func (f MailFigures) bounceRate() float64    { return rate(f.Bounced, f.Sent) }
func (f MailFigures) complaintRate() float64 { return rate(f.Complained, f.Sent) }

func rate(n, of int64) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}

// MailGroup is the figures of one kind of email, or of one organization.
type MailGroup struct {
	ID, Name string
	MailFigures
}

// MailSender is the state of the platform's sender.
type MailSender struct {
	MailFigures
	StoppedAt     *time.Time
	StoppedReason string
	ByKind        []MailGroup
	ByTenant      []MailGroup
}

// Apply records an event on the email it is about, and acts on the new figures.
// An event of another product, or one already known, changes nothing.
func (s *MailSenderService) Apply(ctx context.Context, e MailEvent) error {
	ids := make([]string, 0, 2*len(e.MessageIDs))
	for _, id := range e.MessageIDs {
		if bare := strings.Trim(strings.TrimSpace(id), "<>"); bare != "" {
			ids = append(ids, bare, "<"+bare+">")
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.store.ListEmailDeliveriesByMessage(ctx, ids)
	if err != nil {
		return fmt.Errorf("mail event: %w", err)
	}
	for _, r := range rows {
		mac, err := mailer.RecipientHMAC(r.TenantID.String, e.Address)
		if err != nil {
			return fmt.Errorf("mail event: %w", err)
		}
		if !bytes.Equal(mac, r.RecipientHmac) {
			continue
		}
		changed, err := s.mark(ctx, r, e)
		if err != nil {
			return fmt.Errorf("mail event: %w", err)
		}
		if !changed {
			continue
		}
		if e.Status == mailer.StatusBounced {
			bouncesTotal.WithLabelValues(r.Kind).Inc()
		} else {
			complaintsTotal.WithLabelValues(r.Kind).Inc()
		}
	}
	// Also for an event already known: the first time may have stopped halfway.
	if len(rows) > 0 {
		return s.evaluate(ctx)
	}
	return nil
}

// mark records the event and stops writing to the address, in one step: the
// same event again must not undo an administrator's "Write again".
func (s *MailSenderService) mark(ctx context.Context, r repository.ListEmailDeliveriesByMessageRow, e MailEvent) (bool, error) {
	tx, err := s.store.ConnPool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.store.Queries.WithTx(tx)
	n, err := q.MarkEmailDelivery(ctx, repository.MarkEmailDeliveryParams{ID: r.ID, Status: e.Status})
	if err != nil || n == 0 {
		return false, err
	}
	address := repository.SuppressEmailAddressParams{TenantID: r.TenantID.String, RecipientHmac: r.RecipientHmac, Reason: e.Status}
	if e.Status == mailer.StatusComplained {
		address.TenantID = ""
		if address.RecipientHmac, err = mailer.RecipientHMAC("", e.Address); err != nil {
			return false, err
		}
	}
	if err := q.SuppressEmailAddress(ctx, address); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

type verdict struct {
	warn       bool
	stopReason string
}

func judge(f MailFigures) verdict {
	enough := f.Sent >= mailSenderRateFrom
	switch {
	case enough && f.bounceRate() > stopBounceRate, !enough && f.Bounced >= mailSenderFewBounces:
		return verdict{stopReason: MailStoppedByBounces}
	case f.Complained >= stopComplaints && f.complaintRate() > stopComplaintRate:
		return verdict{stopReason: MailStoppedByComplaints}
	case enough && f.bounceRate() > warnBounceRate, f.Complained > 0:
		return verdict{warn: true}
	}
	return verdict{}
}

// evaluate warns or stops, once for all replicas: the row is locked meanwhile.
func (s *MailSenderService) evaluate(ctx context.Context) error {
	tx, err := s.store.ConnPool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.store.Queries.WithTx(tx)
	row, err := q.LockMailSender(ctx)
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	if row.StoppedAt.Valid {
		return nil
	}
	state, err := s.read(ctx, q, row)
	if err != nil {
		return err
	}
	v := judge(state.MailFigures)
	switch {
	case v.stopReason != "":
		err = q.StopMailSender(ctx, pgtype.Text{String: v.stopReason, Valid: true})
		if err == nil {
			err = recordSender(ctx, tx, "mail_sender.stopped", v.stopReason)
		}
	case v.warn && (!row.WarnedAt.Valid || row.WarnedAt.Time.Before(s.now().Add(-mailSenderWindow))):
		err = q.WarnMailSender(ctx)
	default:
		return nil
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	s.alert(ctx, state, v.stopReason != "")
	return nil
}

func recordSender(ctx context.Context, tx activity.DBTX, action, reason string) error {
	e := activity.Event{Platform: true, Action: action, Target: activity.Ref{Kind: "mail_sender", ID: "platform"}}
	if reason != "" {
		e.Changes = map[string][2]any{"reason": {nil, reason}}
	}
	return activity.Record(ctx, tx, e)
}

// SetStopped is an operator's own decision. Opening counts from now.
func (s *MailSenderService) SetStopped(ctx context.Context, stopped bool) error {
	tx, err := s.store.ConnPool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := s.store.Queries.WithTx(tx)
	row, err := q.LockMailSender(ctx)
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	if row.StoppedAt.Valid == stopped {
		return nil
	}
	if stopped {
		err = q.StopMailSender(ctx, pgtype.Text{String: MailStoppedByPerson, Valid: true})
		if err == nil {
			err = recordSender(ctx, tx, "mail_sender.stopped", MailStoppedByPerson)
		}
	} else {
		err = q.OpenMailSender(ctx)
		if err == nil {
			err = recordSender(ctx, tx, "mail_sender.opened", "")
		}
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return fmt.Errorf("mail sender: %w", err)
	}
	return nil
}

// State is the sender now, with its figures by kind and by organization.
func (s *MailSenderService) State(ctx context.Context) (MailSender, error) {
	row, err := s.store.GetMailSender(ctx)
	if err != nil {
		return MailSender{}, fmt.Errorf("mail sender: %w", err)
	}
	return s.read(ctx, s.store.Queries, row)
}

func (s *MailSenderService) read(ctx context.Context, q *repository.Queries, row repository.CoreMailSender) (MailSender, error) {
	out := MailSender{StoppedReason: row.StoppedReason.String}
	if row.StoppedAt.Valid {
		out.StoppedAt = &row.StoppedAt.Time
	}
	since := s.now().Add(-mailSenderWindow)
	if row.CountedFrom.After(since) {
		since = row.CountedFrom
	}
	rows, err := q.CountPlatformEmails(ctx, since)
	if err != nil {
		return out, fmt.Errorf("mail sender: %w", err)
	}
	kinds, tenants := map[string]MailFigures{}, map[string]MailFigures{}
	for _, r := range rows {
		f := MailFigures{Sent: r.Sent, Bounced: r.Bounced, Complained: r.Complained}
		out.MailFigures = out.plus(f)
		kinds[r.Kind] = kinds[r.Kind].plus(f)
		tenants[r.TenantID] = tenants[r.TenantID].plus(f)
	}
	names := map[string]string{}
	ids := make([]string, 0, len(tenants))
	for id := range tenants {
		ids = append(ids, id)
	}
	named, err := q.ListTenantNames(ctx, ids)
	if err != nil {
		return out, fmt.Errorf("mail sender: %w", err)
	}
	for _, t := range named {
		names[t.TenantID] = t.Name
	}
	out.ByKind, out.ByTenant = groups(kinds, nil), groups(tenants, names)
	return out, nil
}

func (f MailFigures) plus(o MailFigures) MailFigures {
	return MailFigures{Sent: f.Sent + o.Sent, Bounced: f.Bounced + o.Bounced, Complained: f.Complained + o.Complained}
}

// groups puts what came back first: it is what an operator looks for.
func groups(of map[string]MailFigures, names map[string]string) []MailGroup {
	out := make([]MailGroup, 0, len(of))
	for id, f := range of {
		out = append(out, MailGroup{ID: id, Name: names[id], MailFigures: f})
	}
	slices.SortFunc(out, func(a, b MailGroup) int {
		if d := (b.Bounced + b.Complained) - (a.Bounced + a.Complained); d != 0 {
			return int(d)
		}
		if d := b.Sent - a.Sent; d != 0 {
			return int(d)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

var senderAlert = template.Must(template.New("alert").Funcs(template.FuncMap{
	"percent": func(n, of int64) string { return fmt.Sprintf("%.1f%%", 100*rate(n, of)) },
}).Parse(`<p>{{if .Stopped}}<b>Email to addresses nobody confirmed is stopped on {{.Site}}.</b>
Sign-up, invitations and guests get no email. Members who have signed in before still do.{{else}}
<b>Too many emails come back on {{.Site}}.</b> Nothing is stopped yet.{{end}}</p>
<p>Last 7 days: {{.S.Sent}} sent, {{.S.Bounced}} bounced ({{percent .S.Bounced .S.Sent}}), {{.S.Complained}} reported as spam ({{percent .S.Complained .S.Sent}}).
The provider may suspend the account above 2% bounces or 0.2% spam reports.</p>
{{define "table"}}<table cellpadding="6"><tr><th align="left">{{.Title}}</th><th>Sent</th><th>Bounced</th><th>Spam</th></tr>
{{range .Rows}}<tr><td>{{if .Name}}{{.Name}}{{else if .ID}}{{.ID}}{{else}}No organization{{end}}</td><td align="right">{{.Sent}}</td><td align="right">{{.Bounced}}</td><td align="right">{{.Complained}}</td></tr>
{{end}}</table>{{end}}
{{template "table" .Kinds}}{{template "table" .Tenants}}
<p>Open Super admin › Email sender to see the figures{{if .Stopped}} and open it again{{end}}.</p>`))

const alertRows = 10

func (s *MailSenderService) alert(ctx context.Context, state MailSender, stopped bool) {
	logger := util.GetLoggerFromCtx(ctx)
	logger.Error().Int64("sent", state.Sent).Int64("bounced", state.Bounced).Int64("complained", state.Complained).
		Bool("stopped", stopped).Msg("mail sender: too many emails come back")

	type table struct {
		Title string
		Rows  []MailGroup
	}
	first := func(g []MailGroup) []MailGroup { return g[:min(len(g), alertRows)] }
	site := config.Domain()
	var body bytes.Buffer
	if err := senderAlert.Execute(&body, map[string]any{
		"Stopped": stopped, "Site": site, "S": state.MailFigures,
		"Kinds": table{"Kind of email", first(state.ByKind)}, "Tenants": table{"Organization", first(state.ByTenant)},
	}); err != nil {
		logger.Err(err).Msg("mail sender: could not write the alert")
		return
	}
	to, err := s.store.ListSuperAdminAddresses(ctx)
	if err != nil {
		logger.Err(err).Msg("mail sender: could not find who to alert")
		return
	}
	subject := "Too many emails come back on " + site
	if stopped {
		subject = "Email stopped on " + site + ": too many come back"
	}
	for _, address := range to {
		if err := mailer.SendSystem(ctx, mailer.Message{
			Kind: mailer.KindSenderAlert, To: []string{address}, Subject: subject, Body: body.String(), HTML: true,
		}); err != nil {
			logger.Err(err).Msg("mail sender: the alert did not leave")
		}
	}
}
