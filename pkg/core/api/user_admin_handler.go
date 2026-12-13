package core

import (
	"net/http"

	"github.com/cto-up/core-lib/api/helpers"
	core "github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	auth "github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
)

// https://pkg.go.dev/github.com/go-playground/validator/v10#hdr-One_Of
type UserAdminHandler struct {
	// The thirteen operations themselves live on userOps, written once and
	// parameterised by TenantScope — see user_scope.go. What stays here is the
	// generated surface: one line per route, naming the scope.
	userOps
}

func NewUserAdminHandler(store *db.Store, authProvider auth.AuthProvider) *UserAdminHandler {
	return &UserAdminHandler{userOps{
		store:        store,
		authProvider: authProvider,
		userService:  newUserService(store, authProvider),
	}}
}

// AddUser implements openapi.ServerInterface.
func (uh *UserAdminHandler) AddUser(c *gin.Context) {
	uh.addUser(c, uh.SessionTenant)
}

// (PUT /api/v1/users/{userid})
func (uh *UserAdminHandler) UpdateUser(c *gin.Context, userid string) {
	uh.updateUser(c, uh.SessionTenant, userid)
}

// DeleteUser implements openapi.ServerInterface.
func (uh *UserAdminHandler) DeleteUser(c *gin.Context, userid string) {
	uh.deleteUser(c, uh.SessionTenant, userid)
}

// RemoveUserFromTenant removes a user from the current tenant (deletes membership only)
// (DELETE /api/v1/users/{userid}/remove-from-tenant)
func (uh *UserAdminHandler) RemoveUserFromTenant(c *gin.Context, userid string) {
	uh.removeUserFromTenant(c, uh.SessionTenant, userid)
}

// GetUserByID implements openapi.ServerInterface.
func (uh *UserAdminHandler) GetUserByID(c *gin.Context, id string) {
	uh.getUserByID(c, uh.SessionTenant, id)
}

// GetUsers implements openapi.ServerInterface.
func (uh *UserAdminHandler) ListUsers(c *gin.Context, params core.ListUsersParams) {
	uh.listUsers(c, uh.SessionTenant, listParams{
		Page:     params.Page,
		PageSize: params.PageSize,
		SortBy:   params.SortBy,
		Order:    (*string)(params.Order),
		Q:        params.Q,
		Scope:    params.Scope,
		Detail:   params.Detail,
	})
}

// AssignRole implements openopenapi.ServerInterface.
func (uh *UserAdminHandler) AssignRole(c *gin.Context, userID string, role core.Role) {
	uh.assignRole(c, uh.SessionTenant, userID, role)
}

// UnassignRole implements openapi.ServerInterface.
func (uh *UserAdminHandler) UnassignRole(c *gin.Context, userID string, role core.Role) {
	uh.unassignRole(c, uh.SessionTenant, userID, role)
}

// UpdateUserStatus implements openapi.ServerInterface.
func (uh *UserAdminHandler) UpdateUserStatus(c *gin.Context, userID string) {
	uh.updateUserStatus(c, uh.SessionTenant, userID)
}

// ReactivateUser implements openapi.ServerInterface.
func (uh *UserAdminHandler) ReactivateUser(c *gin.Context, userID string) {
	uh.reactivateUser(c, uh.SessionTenant, userID)
}

func (uh *UserAdminHandler) ResetPasswordRequestByAdmin(c *gin.Context, userID string) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	var req struct {
		Email string `json:"email"`
	}
	if err := c.BindJSON(&req); err != nil {
		logger.Err(err).Msg("Failed to bind JSON")
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// check if authorized user is admin
	if !auth.HasAdminPrivileges(c) {
		logger.Error().Msg("Only RESELLER, admin or super admin can reset password")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Only admin or super admin can reset password"})
		return
	}
	subdomain, ok := requestSubdomain(c)
	if !ok {
		return
	}

	user, err := uh.userService.GetUserByTenantIDByID(c, tenantID.(string), userID)
	if err != nil {
		logger.Err(err).Msg("Failed to get user by ID")
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if user.Email != req.Email {
		logger.Error().Msg("Email does not match user ID")
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid email"})
		return
	}

	url, err := getResetPasswordURL(c)
	if err != nil {
		logger.Err(err).Msg("Failed to get reset password URL")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	baseAuthClient, err := uh.authProvider.GetAuthClientForSubdomain(c, subdomain)
	if err != nil {
		logger.Err(err).Msg("Failed to get auth client for subdomain")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to get auth client"})
		return
	}
	if err := resetPasswordRequest(c, baseAuthClient, url, req.Email); err != nil {
		logger.Err(err).Msg("Failed to send password reset email")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Password reset email sent"})
}

// CheckUserExists checks if a user exists globally by email
func (uh *UserAdminHandler) CheckUserExists(c *gin.Context, params core.CheckUserExistsParams) {
	uh.checkUserExists(c, uh.SessionTenant, string(params.Email))
}

// AddUserMembership adds an existing user to the current tenant
func (uh *UserAdminHandler) AddUserMembership(c *gin.Context, userid string) {
	var req core.AddUserMembershipJSONRequestBody
	if err := c.ShouldBindJSON(&req); err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to bind JSON")
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	uh.addUserMembership(c, uh.SessionTenant, userid, req.Roles)
}
