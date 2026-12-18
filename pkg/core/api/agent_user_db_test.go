//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
	"github.com/cto-up/core-lib/pkg/shared/sql"
)

type agentWorldProvider struct{ acceptingProvider }

func (agentWorldProvider) GetAuthClientForSubdomain(context.Context, string) (auth.AuthClient, error) {
	return acceptingClient{}, nil
}

// office#520: an administrator adds an AI agent as a member.
func TestAgentUsers_Integration(t *testing.T) {
	pictureHandler(t) // stores files in memory
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"t1", "t2"} {
		_, err := store.ConnPool.Exec(ctx, `INSERT INTO core_tenants (tenant_id, name, subdomain, allow_password_sign_up, user_id)
			VALUES ($1, $1, $1, false, 'owner')`, id)
		require.NoError(t, err)
	}
	// A full organization: an agent user takes no seat.
	sharedservice.RegisterSeatGuard(func(context.Context, string, []core.Role) error { return errors.New("no seat left") })
	defer sharedservice.RegisterSeatGuard(nil)
	var revoked []string
	sharedservice.RegisterAgentUserDeleted(func(_ context.Context, tenantID, userID string) error {
		revoked = append(revoked, tenantID+"/"+userID)
		return nil
	})
	defer sharedservice.RegisterAgentUserDeleted(nil)

	gin.SetMode(gin.TestMode)
	users := sharedservice.NewSharedUserService(store, nil)
	agents := NewAgentUserHandler(store)
	admin := &UserAdminHandler{userOps: userOps{store: store, authProvider: agentWorldProvider{}, userService: users}}
	members := &TenantMembershipHandler{store: store, authProvider: agentWorldProvider{},
		membershipService: service.NewUserTenantMembershipServiceWithAuth(store, agentWorldProvider{})}

	call := func(role core.Role, tenant, method, path, body string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			c.Set(auth.AUTH_USER_ID, "boss")
			c.Set(auth.AUTH_TENANT_ID_KEY, tenant)
			c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(role): true})
		})
		r.GET("/agent-users", agents.ListAgentUsers)
		r.POST("/agent-users", agents.CreateAgentUser)
		r.DELETE("/agent-users/:id", func(c *gin.Context) { agents.DeleteAgentUser(c, c.Param("id")) })
		r.POST("/users/:id/membership", func(c *gin.Context) { admin.AddUserMembership(c, c.Param("id")) })
		r.POST("/users/:id/roles/:role", func(c *gin.Context) { admin.AssignRole(c, c.Param("id"), core.Role(c.Param("role"))) })
		r.PUT("/users/:id", func(c *gin.Context) { admin.UpdateUser(c, c.Param("id")) })
		r.DELETE("/users/:id", func(c *gin.Context) { admin.DeleteUser(c, c.Param("id")) })
		r.GET("/users/:id/export", func(c *gin.Context) { admin.ExportMemberData(c, c.Param("id")) })
		r.PUT("/tenants/:tenantId/members/:userId", members.UpdateMemberRole)
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, "http://"+tenant+".example.com"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, req)
		return w
	}
	create := func(name string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(core.NewAgentUser{Name: name})
		return call(core.CUSTOMERADMIN, "t1", "POST", "/agent-users", string(body))
	}
	list := func(tenant string) []core.AgentUser {
		w := call(core.CUSTOMERADMIN, tenant, "GET", "/agent-users", "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out []core.AgentUser
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}

	w := create(" Sales agents ")
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var agent core.AgentUser
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &agent))
	assert.Equal(t, "Sales agents", agent.Name)

	row, err := store.GetSharedUserByTenantByID(ctx, repository.GetSharedUserByTenantByIDParams{ID: agent.Id, TenantID: "t1"})
	require.NoError(t, err)
	assert.False(t, row.Email.Valid)
	assert.Equal(t, []string{"USER"}, row.TenantRoles)
	assert.Equal(t, "agent", row.Kind)
	assert.Len(t, list("t1"), 1)
	assert.Empty(t, list("t2"))

	t.Run("the members list says it is an agent, and finds it by its name", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", "/", nil)
		found, err := users.ListUsers(c, "t1", sqlservice.PagingSQL{PageSize: 10}, pgtype.Text{String: "sales", Valid: true})
		require.NoError(t, err)
		require.Len(t, found, 1)
		assert.Equal(t, core.UserKindAgent, *found[0].Kind)

		full, err := users.GetFullUserByID(c, nil, "t1", agent.Id)
		require.NoError(t, err, "no identity is asked for")
		assert.Equal(t, "Sales agents", full.User.Name)
	})

	t.Run("it becomes neither administrator nor member of a second organization", func(t *testing.T) {
		up, _ := json.Marshal(core.UpdateUserJSONRequestBody{Id: agent.Id, Name: "x", Roles: []core.Role{core.CUSTOMERADMIN}})
		for _, r := range [][4]string{
			{"t1", "POST", "/users/" + agent.Id + "/roles/CUSTOMER_ADMIN", ""},
			{"t1", "PUT", "/users/" + agent.Id, string(up)},
			{"t1", "PUT", "/tenants/t1/members/" + agent.Id, `{"roles":["CUSTOMER_ADMIN"]}`},
			{"t2", "POST", "/users/" + agent.Id + "/membership", `{"roles":["USER"]}`},
			{"t1", "DELETE", "/users/" + agent.Id, ""},
			{"t1", "GET", "/users/" + agent.Id + "/export", ""},
		} {
			w := call(core.CUSTOMERADMIN, r[0], r[1], r[2], r[3])
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s %s: %s", r[1], r[2], w.Body.String())
		}
		ms, err := store.ListUserTenantMemberships(ctx, repository.ListUserTenantMembershipsParams{UserID: agent.Id, Status: "active"})
		require.NoError(t, err)
		require.Len(t, ms, 1)
		assert.Equal(t, []string{"USER"}, ms[0].Roles)
	})

	t.Run("only an administrator", func(t *testing.T) {
		for _, r := range [][3]string{
			{"GET", "/agent-users", ""}, {"POST", "/agent-users", `{"name":"x"}`}, {"DELETE", "/agent-users/" + agent.Id, ""},
		} {
			assert.Equal(t, http.StatusForbidden, call(core.USER, "t1", r[0], r[1], r[2]).Code, r[0])
		}
		assert.Len(t, list("t1"), 1)
	})

	t.Run("limits", func(t *testing.T) {
		assert.Equal(t, http.StatusBadRequest, create("  ").Code)
		w := create(strings.Repeat("é", sharedservice.MaxAgentUserName+1))
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "text_too_long")
		assert.Equal(t, http.StatusCreated, create(strings.Repeat("é", sharedservice.MaxAgentUserName)).Code)
		for i := len(list("t1")); i < sharedservice.MaxAgentUsers; i++ {
			require.Equal(t, http.StatusCreated, create(fmt.Sprintf("agent %d", i)).Code)
		}
		w = create("one too many")
		assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
		assert.Contains(t, w.Body.String(), "too_many_items")
		assert.Len(t, list("t1"), sharedservice.MaxAgentUsers)
	})

	t.Run("its picture: an administrator of its organization, and no person's", func(t *testing.T) {
		send := func(role core.Role, tenant, method, id string, file []byte) *httptest.ResponseRecorder {
			form, contentType := pictureForm("file", file)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(method, "/api/v1/users/agents/"+id+"/picture", form)
			c.Request.Header.Set("Content-Type", contentType)
			c.Set(auth.AUTH_USER_ID, "boss")
			c.Set(auth.AUTH_TENANT_ID_KEY, tenant)
			c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(role): true})
			if method == http.MethodPost {
				agents.UploadAgentUserPicture(c, id)
			} else {
				agents.DeleteAgentUserPicture(c, id)
			}
			c.Writer.WriteHeaderNow()
			return w
		}
		stored := func(id string) bool {
			ok, err := agents.files.FileExists(ctx, getProfilePictureFilePath(id))
			require.NoError(t, err)
			return ok
		}
		_, err := store.ConnPool.Exec(ctx, `WITH u AS (INSERT INTO core_users (id, profile) VALUES ('ada', '{"name":"Ada"}') RETURNING id)
			INSERT INTO core_user_tenant_memberships (user_id, tenant_id, roles, status, joined_at) SELECT id, 't1', ARRAY['USER'], 'active', NOW() FROM u`)
		require.NoError(t, err)
		png := func(size int) []byte { return append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, size-8)...) }

		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			assert.Equal(t, http.StatusForbidden, send(core.USER, "t1", method, agent.Id, png(99)).Code)
			assert.Equal(t, http.StatusNotFound, send(core.CUSTOMERADMIN, "t2", method, agent.Id, png(99)).Code)
			assert.Equal(t, http.StatusNotFound, send(core.CUSTOMERADMIN, "t1", method, "ada", png(99)).Code)
		}
		assert.Equal(t, http.StatusRequestEntityTooLarge, send(core.CUSTOMERADMIN, "t1", http.MethodPost, agent.Id, png(maxPictureBytes+1)).Code)
		assert.Equal(t, http.StatusBadRequest, send(core.CUSTOMERADMIN, "t1", http.MethodPost, agent.Id, []byte("GIF89a")).Code)
		assert.False(t, stored(agent.Id))
		assert.False(t, stored("ada"))

		w := send(core.CUSTOMERADMIN, "t1", http.MethodPost, agent.Id, png(maxPictureBytes))
		assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.True(t, stored(agent.Id))
		for range 2 {
			assert.Equal(t, http.StatusNoContent, send(core.CUSTOMERADMIN, "t1", http.MethodDelete, agent.Id, nil).Code)
			assert.False(t, stored(agent.Id))
		}
		// Left in place: deleting the agent user removes it.
		assert.Equal(t, http.StatusOK, send(core.CUSTOMERADMIN, "t1", http.MethodPost, agent.Id, png(99)).Code)
	})

	t.Run("deleted from its own organization only, and its keys go", func(t *testing.T) {
		assert.Equal(t, http.StatusNotFound, call(core.CUSTOMERADMIN, "t2", "DELETE", "/agent-users/"+agent.Id, "").Code)
		assert.Empty(t, revoked)
		assert.Equal(t, http.StatusNoContent, call(core.CUSTOMERADMIN, "t1", "DELETE", "/agent-users/"+agent.Id, "").Code)
		assert.Equal(t, []string{"t1/" + agent.Id}, revoked)
		assert.Len(t, list("t1"), sharedservice.MaxAgentUsers-1)
		pictured, err := agents.files.FileExists(ctx, getProfilePictureFilePath(agent.Id))
		require.NoError(t, err)
		assert.False(t, pictured)
		kept, err := store.GetSharedUserByID(ctx, agent.Id)
		require.NoError(t, err)
		assert.Equal(t, "Sales agents", kept.Profile.Name)
	})
}
