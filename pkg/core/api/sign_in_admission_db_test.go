//go:build testutils

package core

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

type admissionRules struct {
	auth.SignInRules
	admit func(auth.SignIn, *auth.Membership) (auth.Admission, error)
	stop  error
	out   error
}

func (r admissionRules) Admit(_ context.Context, _ string, s auth.SignIn, m *auth.Membership) (auth.Admission, error) {
	return r.admit(s, m)
}

func (r admissionRules) MayStopAdministering(context.Context, string, string) error { return r.stop }

func (r admissionRules) MayInvite(context.Context, string, string) error { return r.out }

// ssoIdentity is an identity provider that holds one account.
type ssoIdentity struct {
	auth.AuthProvider
	auth.AuthClient
	uid    string
	claims map[string]any
}

func (p *ssoIdentity) GetProviderName() string        { return "kratos" }
func (p *ssoIdentity) GetAuthClient() auth.AuthClient { return p }
func (p *ssoIdentity) VerifySessionCredential(context.Context, auth.SessionCredential) (*auth.Token, error) {
	claims := map[string]any{"email": p.uid + "@alpha.com", "name": p.uid}
	if p.claims != nil {
		claims[auth.AUTH_TENANT_MEMBERSHIPS] = []any{p.claims}
	}
	return &auth.Token{UID: p.uid, SessionID: "session-" + p.uid, Provider: "sso", Claims: claims}, nil
}
func (p *ssoIdentity) GetUser(context.Context, string) (*auth.UserRecord, error) {
	return &auth.UserRecord{UID: p.uid}, nil
}
func (p *ssoIdentity) SetCustomUserClaims(_ context.Context, _ string, claims map[string]any) error {
	p.claims, _ = claims["tenant_memberships"].(map[string]any)
	return nil
}

func completeSignIn(t *testing.T, store *db.Store, who *ssoIdentity) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/public-api/v1/auth/social/complete", nil)
	c.Request.Header.Set("X-Session-Token", "token")
	c.Set(auth.AUTH_TENANT_ID_KEY, "alpha")
	uh := &UserHandler{store: store, authProvider: who, userService: access.NewSharedUserService(store, nil)}
	uh.CompleteSocialSignIn(c)
	return w
}

func TestSignInRulesAtTheEndOfASignIn(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := t.Context()
	_, err := store.CreateTenant(ctx, repository.CreateTenantParams{UserID: "owner", TenantID: "alpha", Name: "alpha", Subdomain: "alpha"})
	require.NoError(t, err)
	person := func(t *testing.T, id, status, role string) *ssoIdentity {
		_, err := store.CreateSharedUser(ctx, repository.CreateSharedUserParams{ID: id, Email: id + "@alpha.com", Profile: subentity.UserProfile{Name: id}})
		require.NoError(t, err)
		_, err = store.AddSharedUserToTenant(ctx, repository.AddSharedUserToTenantParams{UserID: id, TenantID: "alpha", TenantRoles: []string{role}, Status: status})
		require.NoError(t, err)
		p := &ssoIdentity{uid: id}
		if status == service.StatusActive {
			p.claims = map[string]any{"tenant_id": "alpha", "roles": []any{role}}
		}
		return p
	}
	row := func(t *testing.T, id string) repository.CoreUserTenantMembership {
		m, err := store.GetSharedUserTenantMembership(ctx, repository.GetSharedUserTenantMembershipParams{UserID: id, TenantID: "alpha"})
		require.NoError(t, err)
		return m
	}
	rules := func(t *testing.T, r admissionRules) {
		auth.SetSignInRules(r)
		t.Cleanup(func() { auth.SetSignInRules(nil) })
	}
	admits := func(role string) func(auth.SignIn, *auth.Membership) (auth.Admission, error) {
		return func(auth.SignIn, *auth.Membership) (auth.Admission, error) {
			return auth.Admission{Admit: true, Role: role}, nil
		}
	}

	t.Run("no rules: a tenant without sign-up refuses", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, completeSignIn(t, store, &ssoIdentity{uid: "nobody"}).Code)
	})

	t.Run("admitted into it, with the role, once", func(t *testing.T) {
		var seen auth.SignIn
		rules(t, admissionRules{admit: func(s auth.SignIn, m *auth.Membership) (auth.Admission, error) {
			seen = s
			return auth.Admission{Admit: true, Role: "CUSTOMER_ADMIN"}, nil
		}})
		ann := &ssoIdentity{uid: "ann"}
		w := completeSignIn(t, store, ann)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.JSONEq(t, `{"provisioned":true}`, w.Body.String())
		require.Equal(t, auth.SignIn{SessionID: "session-ann", UserID: "ann", Email: "ann@alpha.com", Provider: "sso"}, seen)
		require.Equal(t, []string{"CUSTOMER_ADMIN"}, row(t, "ann").Roles)

		ann.claims = map[string]any{"tenant_id": "alpha", "roles": []any{"CUSTOMER_ADMIN"}}
		require.JSONEq(t, `{"provisioned":false}`, completeSignIn(t, store, ann).Body.String())
	})

	t.Run("a member's role follows, or stays when none is given", func(t *testing.T) {
		mia := person(t, "mia", service.StatusActive, "USER")
		rules(t, admissionRules{admit: admits("")})
		require.JSONEq(t, `{"provisioned":false}`, completeSignIn(t, store, mia).Body.String())
		require.Equal(t, []string{"USER"}, row(t, "mia").Roles)
		rules(t, admissionRules{admit: admits("CUSTOMER_ADMIN")})
		require.Equal(t, http.StatusOK, completeSignIn(t, store, mia).Code)
		require.Equal(t, []string{"CUSTOMER_ADMIN"}, row(t, "mia").Roles)
	})

	t.Run("a pending invitation is accepted with the invited role", func(t *testing.T) {
		dan := person(t, "dan", service.StatusPending, "CUSTOMER_ADMIN")
		rules(t, admissionRules{admit: admits("USER")})
		w := completeSignIn(t, store, dan)
		require.JSONEq(t, `{"provisioned":true}`, w.Body.String())
		require.Equal(t, service.StatusActive, row(t, "dan").Status)
		require.Equal(t, []string{"CUSTOMER_ADMIN"}, row(t, "dan").Roles)
	})

	t.Run("a refusal changes nothing", func(t *testing.T) {
		carl := person(t, "carl", service.StatusInactive, "USER")
		rules(t, admissionRules{admit: func(_ auth.SignIn, m *auth.Membership) (auth.Admission, error) {
			require.Equal(t, service.StatusInactive, m.Status)
			return auth.Admission{}, &auth.SignInRefusal{Code: "membership_inactive", Message: "m"}
		}})
		w := completeSignIn(t, store, carl)
		require.Equal(t, http.StatusForbidden, w.Code)
		require.Contains(t, w.Body.String(), "membership_inactive")
		require.Equal(t, service.StatusInactive, row(t, "carl").Status)
	})

	t.Run("a full plan refuses as it refuses an invitation", func(t *testing.T) {
		access.RegisterSeatGuard(func(context.Context, string, []core.Role) error { return context.Canceled })
		t.Cleanup(func() { access.RegisterSeatGuard(nil) })
		rules(t, admissionRules{admit: admits("USER")})
		require.Equal(t, http.StatusPaymentRequired, completeSignIn(t, store, &ssoIdentity{uid: "eve"}).Code)
	})

	t.Run("somebody their directory keeps out is not invited", func(t *testing.T) {
		bob := person(t, "bob", service.StatusInactive, "USER")
		refusal := &auth.SignInRefusal{Status: http.StatusConflict, Code: "sso_kept_out"}
		rules(t, admissionRules{out: refusal})
		_, err := service.NewUserTenantMembershipServiceWithAuth(store, bob).InviteUser(ctx, "bob@alpha.com", "alpha", nil, "owner", "")
		require.ErrorIs(t, err, error(refusal))
		require.Equal(t, service.StatusInactive, row(t, "bob").Status)
	})

	t.Run("who may not stop administering is neither demoted nor removed", func(t *testing.T) {
		kim := person(t, "kim", service.StatusActive, "CUSTOMER_ADMIN")
		refusal := &auth.SignInRefusal{Status: http.StatusConflict, Code: "sso_last_password_keeper"}
		rules(t, admissionRules{stop: refusal})
		members := service.NewUserTenantMembershipServiceWithAuth(store, kim)
		require.ErrorIs(t, members.RemoveMember(ctx, "alpha", "kim"), error(refusal))
		require.ErrorIs(t, members.UpdateMemberRoles(ctx, "alpha", "kim", []core.Role{core.USER}), error(refusal))
		require.NoError(t, members.UpdateMemberRoles(ctx, "alpha", "kim", []core.Role{core.CUSTOMERADMIN}))
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		users := access.NewSharedUserService(store, nil)
		require.ErrorIs(t, users.RemoveUserFromTenant(c, kim, "alpha", "kim"), error(refusal))
		require.ErrorIs(t, users.UnassignRole(c, kim, "alpha", "kim", core.CUSTOMERADMIN), error(refusal))
		_, err := service.NewMembershipLifecycleService(store, kim).ScheduleDeletion(ctx, "kim", core.AccountDeletionRequest{ConfirmEmail: "kim@alpha.com"})
		require.ErrorIs(t, err, error(refusal))
		require.Equal(t, []string{"CUSTOMER_ADMIN"}, row(t, "kim").Roles)
	})
}
