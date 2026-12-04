package mailer

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// KindOrganizationEmailFailing tells an organization's administrators that
// their own account no longer sends (office#499). It leaves by the platform.
const KindOrganizationEmailFailing = "core.organization_email_failing"

// FailingStrikes is how many refusals in a row make an account a failing one.
const FailingStrikes = 3

// strikesOf counts what says the account is wrong. A refused recipient or
// message says nothing about it, nor does a caller who gave up.
func strikesOf(err error) (strikes int32, class, answer string) {
	if errors.Is(err, context.Canceled) {
		return 0, "", ""
	}
	class, answer = Refusal(err)
	switch class {
	case "auth", "account_unavailable", "sign_in_again":
		return FailingStrikes, class, answer
	case "dial", "host_refused", "timeout", "tls", "connection", "sender_rejected":
		return 1, class, answer
	}
	return 0, class, answer
}

// follow keeps whether an organization's account works, and tells its
// administrators when it stops. Any sender by that account counts: the mail
// server does not know which one it refused.
func (l *deliveryLog) follow(ctx context.Context, a Account, m Message, sendErr error) {
	if a.Ref == "" || a.Ref == SystemRef || m.TenantID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := l.followed(ctx, a, m.TenantID, sendErr); err != nil {
		logger := util.GetLoggerFromCtx(ctx)
		logger.Err(err).Str("connection", a.Ref).Msg("mailer: the state of an organization's email was not kept")
	}
}

func (l *deliveryLog) followed(ctx context.Context, a Account, tenantID string, sendErr error) error {
	if sendErr == nil {
		return l.store.OrganizationEmailWorks(ctx, repository.OrganizationEmailWorksParams{TenantID: tenantID, ConnectionID: a.Ref})
	}
	strikes, class, answer := strikesOf(sendErr)
	if strikes == 0 {
		return nil
	}
	now := l.now()
	if err := l.store.OrganizationEmailRefused(ctx, repository.OrganizationEmailRefusedParams{
		TenantID: tenantID, ConnectionID: a.Ref, Added: strikes, Moment: now,
		LastError: class, LastAnswer: pgtype.Text{String: answer, Valid: answer != ""},
	}); err != nil {
		return err
	}
	claimed, err := l.store.ClaimOrganizationEmailAlert(ctx, repository.ClaimOrganizationEmailAlertParams{
		TenantID: tenantID, ConnectionID: a.Ref, Enough: FailingStrikes,
		Moment: pgtype.Timestamptz{Time: now, Valid: true}, QuietSince: pgtype.Timestamptz{Time: now.Add(-24 * time.Hour), Valid: true},
	})
	if err != nil || len(claimed) == 0 {
		return err
	}
	what := "The server cannot be reached, or refuses to send."
	switch class {
	case "auth":
		what = "The server refuses the user name or the password."
	case "account_unavailable":
		what = "Its password cannot be read."
	case "sign_in_again":
		what = "Its provider no longer accepts the sign-in: open the connection in Connections and select Connect."
	case "sender_rejected":
		what = "The server does not let this user name send from " + a.From + "."
	}
	title := "Your organization's email no longer leaves by your mail server."
	if a.From != "" {
		title = "Your organization's email no longer leaves from " + a.From + "."
	}
	return l.tellAdministrators(ctx, tenantID, notice{
		Kind: KindOrganizationEmailFailing, Scope: claimed[0],
		Subject: "Your organization's email no longer leaves",
		Title:   title, What: what, Answer: answer,
		Then: "Invitations, meetings and reminders are not sent until this is corrected. Password and sign-in emails still leave.",
	})
}

// notice is an email to an organization's administrators about its own account.
type notice struct {
	Kind, Scope, Subject, Title, What, Answer, Then string
	// Link opens the settings of that scope.
	Link string
}

var administratorsEmail = template.Must(template.New("administrators").Parse(`<p><b>{{.Title}}</b> {{.What}}</p>
{{if .Answer}}<p>The server answered: {{.Answer}}</p>{{end}}
<p>{{.Then}}</p>
<p>{{if .Link}}<a href="{{.Link}}">Open Organization email</a>{{else}}Open Administration › Organization email.{{end}}</p>`))

// tellAdministrators writes to an organization's administrators by the platform.
func (l *deliveryLog) tellAdministrators(ctx context.Context, tenantID string, n notice) error {
	tenant, err := l.store.GetTenantByTenantID(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("the organization to alert: %w", err)
	}
	to, err := l.store.ListTenantAdministrators(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("whom to alert: %w", err)
	}
	if domain := config.Domain(); domain != "" && tenant.Subdomain != "" {
		n.Link = "https://" + tenant.Subdomain + "." + domain + "/admin/organization-email"
		if n.Scope != "" {
			n.Link += "?scope=" + n.Scope
		}
	}
	var body strings.Builder
	if err := administratorsEmail.Execute(&body, n); err != nil {
		return err
	}
	var failed []error
	for _, address := range to {
		failed = append(failed, SendSystem(ctx, Message{
			Kind: n.Kind, TenantID: tenantID, To: []string{address}, Subject: n.Subject, Body: body.String(), HTML: true,
		}))
	}
	return errors.Join(failed...)
}
