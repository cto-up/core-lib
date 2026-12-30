package auth

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

// SignIn is a session as it finishes signing in on a tenant's address.
type SignIn struct {
	SessionID string
	UserID    string
	Email     string
	// Provider is the social or company provider the session came through, ""
	// for a password, a code or a key.
	Provider string
}

// Membership is a person's row in a tenant.
type Membership struct {
	Status string
	Roles  []string
}

// Admission is what the rules say of a sign-in. The zero value leaves it to
// core's own rules.
type Admission struct {
	Admit bool
	// Role to give, or "" to leave the member's as it is.
	Role string
}

// SignInRules are the questions a product may ask about sign-in (ADR 105),
// installed once at boot. Without them core's own rules apply alone. A refusal
// is a *SignInRefusal.
type SignInRules interface {
	// Admit answers when a sign-in finishes on a tenant's address, member or
	// not; m is nil when there is no membership.
	Admit(ctx context.Context, tenantID string, s SignIn, m *Membership) (Admission, error)
	// MayAct answers at every request of a member; it may set
	// u.SecondFactorAtIdP and u.SessionEndsAt.
	MayAct(ctx context.Context, tenantID, sessionID string, u *AuthenticatedUser) error
	// MayStopAdministering answers before a member is removed, demoted, or leaves.
	MayStopAdministering(ctx context.Context, tenantID, userID string) error
	// MayInvite answers before an administrator adds or invites an email.
	MayInvite(ctx context.Context, tenantID, email string) error
}

var signInRules atomic.Pointer[SignInRules]

// SetSignInRules installs the rules; nil removes them.
func SetSignInRules(r SignInRules) {
	if r == nil {
		signInRules.Store(nil)
		return
	}
	signInRules.Store(&r)
}

func AdmitSignIn(ctx context.Context, tenantID string, s SignIn, m *Membership) (Admission, error) {
	if r := signInRules.Load(); r != nil {
		return (*r).Admit(ctx, tenantID, s, m)
	}
	return Admission{}, nil
}

func MayAct(ctx context.Context, tenantID, sessionID string, u *AuthenticatedUser) error {
	if r := signInRules.Load(); r != nil {
		return (*r).MayAct(ctx, tenantID, sessionID, u)
	}
	return nil
}

func MayStopAdministering(ctx context.Context, tenantID, userID string) error {
	if r := signInRules.Load(); r != nil {
		return (*r).MayStopAdministering(ctx, tenantID, userID)
	}
	return nil
}

func MayInvite(ctx context.Context, tenantID, email string) error {
	if r := signInRules.Load(); r != nil {
		return (*r).MayInvite(ctx, tenantID, email)
	}
	return nil
}

// ErrorCodeSignInUnchecked: the rules could not be read. The person did
// nothing wrong and must not be sent to sign in again.
const ErrorCodeSignInUnchecked = "sign_in_unchecked"

// SignInRefusal is an answer of the rules that the person must see.
type SignInRefusal struct {
	Status  int
	Code    string
	Message string
}

func (r *SignInRefusal) Error() string { return r.Code + ": " + r.Message }

// AbortIfSignInRefused writes err when it is a refusal of the sign-in rules,
// and says whether it was one.
func AbortIfSignInRefused(c *gin.Context, err error) bool {
	var refusal *SignInRefusal
	if !errors.As(err, &refusal) {
		return false
	}
	status := refusal.Status
	if status == 0 {
		status = http.StatusForbidden
	}
	c.AbortWithStatusJSON(status, gin.H{"status": status, "id": refusal.Code, "code": refusal.Code, "message": refusal.Message})
	return true
}

// HeaderSessionEndsAt tells the app when a session with an end of its own
// stops, so that it can warn before.
const HeaderSessionEndsAt = "X-Session-Ends-At"

// WriteSessionEnd sets it for a session that has one.
func WriteSessionEnd(c *gin.Context, u *AuthenticatedUser) {
	if !u.SessionEndsAt.IsZero() {
		c.Header(HeaderSessionEndsAt, u.SessionEndsAt.UTC().Format(time.RFC3339))
	}
}
