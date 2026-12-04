package core

import (
	"errors"
	"net/url"
	"time"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
)

// emailOutcome rides beside the result of a write that also sends a mail. The
// write stands whether or not the mail went out, so a failed mail does not fail
// the request — but the caller must hear that nobody was told, and why.
type emailOutcome struct {
	EmailSent  bool   `json:"email_sent"`
	EmailError string `json:"email_error,omitempty"`
	// EmailCode names the causes a page has words for.
	EmailCode string `json:"email_code,omitempty"`
	// EmailSince is when the address bounced or its owner complained.
	EmailSince *time.Time `json:"email_since,omitempty"`
	// EmailSite is where the person signs in, for whoever tells them instead.
	EmailSite string `json:"email_site,omitempty"`
}

func (o emailOutcome) at(signIn string) emailOutcome {
	if u, err := url.Parse(signIn); err == nil && !o.EmailSent {
		o.EmailSite = u.Host
	}
	return o
}

func emailOutcomeOf(err error) emailOutcome {
	var suppressed *mailer.SuppressedError
	if errors.As(err, &suppressed) {
		return emailOutcome{EmailError: err.Error(), EmailCode: "address_" + suppressed.Reason, EmailSince: &suppressed.Since}
	}
	if errors.Is(err, mailer.ErrSenderStopped) {
		return emailOutcome{EmailError: err.Error(), EmailCode: "sender_stopped"}
	}
	if errors.Is(err, mailer.ErrDailyLimit) {
		return emailOutcome{EmailError: err.Error(), EmailCode: "daily_limit"}
	}
	if err != nil {
		return emailOutcome{EmailError: err.Error()}
	}
	return emailOutcome{EmailSent: true}
}

type userWithEmail struct {
	core.User
	emailOutcome
}

type signupResponse struct {
	repository.CoreUser
	emailOutcome
}
