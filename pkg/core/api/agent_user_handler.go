package core

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
)

// AgentUserHandler is where an administrator adds and removes the AI agents of
// the organization on the host.
type AgentUserHandler struct {
	agents *sharedservice.AgentUserService
}

func NewAgentUserHandler(store *db.Store) *AgentUserHandler {
	return &AgentUserHandler{agents: sharedservice.NewAgentUserService(store)}
}

// ListAgentUsers implements core.ServerInterface.
func (h *AgentUserHandler) ListAgentUsers(c *gin.Context) {
	tenantID, ok := administeredTenant(c)
	if !ok {
		return
	}
	agents, err := h.agents.List(c, tenantID)
	if err != nil {
		writeAgentUserError(c, err)
		return
	}
	out := make([]core.AgentUser, len(agents))
	for i, a := range agents {
		out[i] = core.AgentUser{Id: a.ID, Name: a.Name, CreatedAt: a.CreatedAt}
	}
	c.JSON(http.StatusOK, out)
}

// CreateAgentUser implements core.ServerInterface.
func (h *AgentUserHandler) CreateAgentUser(c *gin.Context) {
	tenantID, ok := administeredTenant(c)
	if !ok {
		return
	}
	var req core.NewAgentUser
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	a, err := h.agents.Create(c, tenantID, req.Name, c.GetString(auth.AUTH_USER_ID))
	if err != nil {
		writeAgentUserError(c, err)
		return
	}
	c.JSON(http.StatusCreated, core.AgentUser{Id: a.ID, Name: a.Name, CreatedAt: a.CreatedAt})
}

// DeleteAgentUser implements core.ServerInterface.
func (h *AgentUserHandler) DeleteAgentUser(c *gin.Context, id string) {
	tenantID, ok := administeredTenant(c)
	if !ok {
		return
	}
	if err := h.agents.Delete(c, tenantID, id); err != nil {
		writeAgentUserError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// administeredTenant is the host's tenant when the caller administers it. A
// key or an API token does not: an agent must not make agents.
func administeredTenant(c *gin.Context) (string, bool) {
	_, isAPIToken := c.Get("api_token")
	if isAPIToken || !auth.HasAdminPrivileges(c) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("only an administrator of the organization manages its agent users"))
		return "", false
	}
	tenantID := c.GetString(auth.AUTH_TENANT_ID_KEY)
	if tenantID == "" {
		c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("a tenant is required"))
		return "", false
	}
	return tenantID, true
}

func writeAgentUserError(c *gin.Context, err error) {
	var limit sharedservice.AgentUserLimitError
	switch {
	case errors.As(err, &limit):
		code := "too_many_items"
		if limit.Field == "name" {
			code = "text_too_long"
		}
		c.JSON(http.StatusUnprocessableEntity, core.AgentUserProblem{
			Code: &code, Message: limit.Error(), Field: &limit.Field, Size: &limit.Size, Limit: &limit.Limit,
		})
	case errors.Is(err, sharedservice.ErrAgentUserUnnamed):
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
	case errors.Is(err, sharedservice.ErrAgentUserNotFound):
		c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
	default:
		logCtxErr(c, err).Msg("agent users")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
	}
}
