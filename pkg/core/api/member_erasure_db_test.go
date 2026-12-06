//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

// erasingContributor records each tenant-scoped erase, and can be told to fail.
type erasingContributor struct {
	mu     sync.Mutex
	erased []string
	fail   bool
}

func (e *erasingContributor) Name() string { return "test-member-erasure" }
func (e *erasingContributor) LeaveImpacts(context.Context, string, string) ([]core.LeaveImpact, error) {
	return nil, nil
}
func (e *erasingContributor) ApplyLeaveDecisions(context.Context, string, string, []core.LeaveDecision) error {
	return nil
}
func (e *erasingContributor) Export(context.Context, string) (any, error) { return nil, nil }
func (e *erasingContributor) Erase(_ context.Context, userID, tenantID string, scope access.EraseScope) error {
	if e.fail {
		return errors.New("module refused")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.erased = append(e.erased, userID+"@"+tenantID+":"+string(scope))
	return nil
}

func TestEraseRemovedMember_Integration(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		_, err := store.ConnPool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id) VALUES ('t1', 't1 org', 't1', false, 'owner')`)
	member := func(id, status string, roles ...string) {
		exec(`INSERT INTO core_users (id, email, profile, roles) VALUES ($1, $2, '{}', '{}')`, id, id+"@example.com")
		exec(`INSERT INTO core_user_tenant_memberships (user_id, tenant_id, status, joined_at, roles) VALUES ($1, 't1', $2, NOW(), $3)`,
			id, status, roles)
	}
	member("admin", "active", "CUSTOMER_ADMIN")
	member("gone", "inactive", "USER")
	member("stillHere", "active", "USER")
	member("goneAdmin", "inactive", "ADMIN")
	member("failing", "inactive", "USER")

	contributor := &erasingContributor{}
	access.RegisterUserDataContributor(contributor)
	access.SetPersonalDataAccessStore(store)

	claims := &claimRemover{}
	gin.SetMode(gin.TestMode)
	adminH := &UserAdminHandler{userOps{store: store, authProvider: fakeProvider{client: claims}}}
	customerAdmin := map[string]interface{}{string(core.CUSTOMERADMIN): true}

	erase := func(userID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/admin-api/v1/users/x/erasure", nil)
		c.Set(auth.AUTH_USER_ID, "admin")
		c.Set(auth.AUTH_TENANT_ID_KEY, "t1")
		c.Set(auth.AUTH_CLAIMS, customerAdmin)
		adminH.EraseRemovedMember(c, userID)
		c.Writer.WriteHeaderNow()
		return w
	}
	rowExists := func(userID string) bool {
		var n int
		require.NoError(t, store.ConnPool.QueryRow(ctx,
			`SELECT count(*) FROM core_user_tenant_memberships WHERE user_id = $1 AND tenant_id = 't1'`, userID).Scan(&n))
		return n == 1
	}

	t.Run("a removed member's data and membership go, and the act is logged", func(t *testing.T) {
		w := erase("gone")
		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		assert.Contains(t, contributor.erased, "gone@t1:tenant_dormancy")
		assert.False(t, rowExists("gone"))
		assert.Contains(t, claims.removed, "gone@t1")

		require.Eventually(t, func() bool {
			rows, err := store.ListPersonalDataAccess(ctx, repository.ListPersonalDataAccessParams{RowLimit: 10})
			if err != nil {
				return false
			}
			for _, r := range rows {
				if r.ActorUserID == "admin" && r.SubjectUserID == "gone" && r.Resource == "core.member_erasure" {
					return true
				}
			}
			return false
		}, 5*time.Second, 50*time.Millisecond)
	})

	t.Run("an active member is refused, untouched", func(t *testing.T) {
		w := erase("stillHere")
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		var r core.MemberActionRefusal
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &r))
		assert.Equal(t, core.MemberStillActive, r.Reason)
		assert.True(t, rowExists("stillHere"))
		assert.NotContains(t, contributor.erased, "stillHere@t1:tenant_dormancy")
	})

	t.Run("a removed member who outranks the caller is refused", func(t *testing.T) {
		require.Equal(t, http.StatusForbidden, erase("goneAdmin").Code)
		assert.True(t, rowExists("goneAdmin"))
	})

	t.Run("no membership is not found", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, erase("gone").Code, "erased already")
	})

	t.Run("a module that fails keeps the row, so the erasure can be retried", func(t *testing.T) {
		contributor.fail = true
		defer func() { contributor.fail = false }()
		require.Equal(t, http.StatusInternalServerError, erase("failing").Code)
		assert.True(t, rowExists("failing"))
	})
}
