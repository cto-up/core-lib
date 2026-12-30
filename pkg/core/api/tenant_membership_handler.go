package core

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
)

type TenantMembershipHandler struct {
	store             *db.Store
	authProvider      auth.AuthProvider
	membershipService *service.UserTenantMembershipService
}

func NewTenantMembershipHandler(
	store *db.Store,
	authProvider auth.AuthProvider,
) *TenantMembershipHandler {
	return &TenantMembershipHandler{
		store:             store,
		authProvider:      authProvider,
		membershipService: service.NewUserTenantMembershipServiceWithAuth(store, authProvider),
	}
}

// membershipErrorStatus maps a service error to a status the caller can act on.
// These are all situations a user can resolve themselves — an unknown email, an
// expired invitation, a seat limit — so they must not arrive as an opaque 500.
func membershipErrorStatus(err error) int {
	switch {
	case errors.Is(err, service.ErrUserNotFound), errors.Is(err, service.ErrNotMember):
		return http.StatusNotFound
	case errors.Is(err, service.ErrAlreadyMember):
		return http.StatusConflict
	case errors.Is(err, service.ErrNoInvitation):
		return http.StatusNotFound
	case errors.Is(err, service.ErrInvitationExpired):
		return http.StatusGone
	case errors.Is(err, sharedservice.ErrAgentUser):
		return http.StatusBadRequest
	case errors.Is(err, sharedservice.ErrSeatRefused):
		return http.StatusPaymentRequired
	default:
		return http.StatusInternalServerError
	}
}

// ListMyTenants implements core.ServerInterface.
// (GET /api/v1/users/me/tenants)
func (h *TenantMembershipHandler) ListMyTenants(c *gin.Context) {
	h.ListUserTenants(c)
}

// ListMyPendingInvitations implements core.ServerInterface.
// (GET /api/v1/users/me/tenants/pending)
func (h *TenantMembershipHandler) ListMyPendingInvitations(c *gin.Context) {
	h.ListPendingInvitations(c)
}

// AcceptInvitation implements core.ServerInterface.
// (POST /public-api/v1/invitations/accept)
//
// Public on purpose, exactly like /public-api/v1/auth/social/complete: an
// invitee has a pending row and NO membership claim for the inviting tenant, so
// the auth middleware — which evaluates against the host's tenant — would 401
// them before this code ever ran. The session is verified here instead, and the
// tenant comes from Origin (the invitation email links to the tenant's own
// host). The alternative is letting the caller name a tenant, which is the one
// thing tenancy in this codebase never does.
func (h *TenantMembershipHandler) AcceptInvitation(c *gin.Context) {
	userID, tenantID, ok := h.invitationCaller(c)
	if !ok {
		return
	}

	if err := h.membershipService.AcceptInvitation(c.Request.Context(), userID, tenantID); err != nil {
		logCtxErr(c, err).
			Str("tenant_id", tenantID).Msg("Failed to accept invitation")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}
	c.Status(http.StatusNoContent)
}

// RejectInvitation implements core.ServerInterface.
// (POST /public-api/v1/invitations/reject)
func (h *TenantMembershipHandler) RejectInvitation(c *gin.Context) {
	userID, tenantID, ok := h.invitationCaller(c)
	if !ok {
		return
	}

	if err := h.membershipService.RejectInvitation(c.Request.Context(), userID, tenantID); err != nil {
		logCtxErr(c, err).
			Str("tenant_id", tenantID).Msg("Failed to reject invitation")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}
	c.Status(http.StatusNoContent)
}

// invitationCaller verifies the Kratos session itself — the auth middleware does
// not run on /public-api — and resolves the tenant from the request's host.
func (h *TenantMembershipHandler) invitationCaller(c *gin.Context) (string, string, bool) {
	logger := util.GetLoggerFromCtx(c.Request.Context())

	cred, ok := auth.ExtractSessionCredential(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(errors.New("no session")))
		return "", "", false
	}
	token, err := h.authProvider.GetAuthClient().VerifySessionCredential(c.Request.Context(), cred)
	if err != nil {
		logger.Warn().Err(err).Msg("Invitation: session verification failed")
		c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(errors.New("invalid session")))
		return "", "", false
	}

	tenantID := c.GetString(auth.AUTH_TENANT_ID_KEY)
	if tenantID == "" {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(errors.New("no tenant for this host")))
		return "", "", false
	}
	return token.UID, tenantID, true
}

// ListMyTenantsAnyHost implements core.ServerInterface.
// (GET /public-api/v1/me/tenants)
//
// The caller's memberships on a host with no tenant (office#59): a mobile app
// signs in before it has a workspace. The session is verified here, as in
// AcceptInvitation, and only that identity's memberships are returned.
func (h *TenantMembershipHandler) ListMyTenantsAnyHost(c *gin.Context) {
	cred, ok := auth.ExtractSessionCredential(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(errors.New("no session")))
		return
	}
	token, err := h.authProvider.GetAuthClient().VerifySessionCredential(c.Request.Context(), cred)
	if err != nil {
		c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(errors.New("invalid session")))
		return
	}
	memberships, err := h.membershipService.GetUserTenants(c.Request.Context(), token.UID)
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to get user tenants")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.JSON(http.StatusOK, memberships)
}

// ListUserTenants returns all tenants the current user belongs to
// GET /api/v1/users/me/tenants
func (h *TenantMembershipHandler) ListUserTenants(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())

	userID := c.GetString(auth.AUTH_USER_ID)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, helpers.ErrorStringResponse("no authenticated user on the request"))
		return
	}

	memberships, err := h.membershipService.GetUserTenants(c.Request.Context(), userID)
	if err != nil {
		logger.Err(err).Msg("Failed to get user tenants")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, memberships)
}

// ListPendingInvitations returns all pending invitations for the current user
// GET /api/v1/users/me/tenants/pending
func (h *TenantMembershipHandler) ListPendingInvitations(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	userID := c.GetString(auth.AUTH_USER_ID)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, helpers.ErrorStringResponse("no authenticated user on the request"))
		return
	}

	invitations, err := h.membershipService.GetPendingInvitations(c.Request.Context(), userID)
	if err != nil {
		logger.Err(err).Msg("Failed to get pending invitations")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, invitations)
}

// AcceptTenantInvitation accepts a pending invitation
// POST /api/v1/users/me/tenants/{tenantId}/accept
func (h *TenantMembershipHandler) AcceptTenantInvitation(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	userID := c.GetString(auth.AUTH_USER_ID)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, helpers.ErrorStringResponse("no authenticated user on the request"))
		return
	}

	tenantID := c.Param("tenantId")
	if tenantID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "tenant_id is required"})
		return
	}

	if err := h.membershipService.AcceptInvitation(c.Request.Context(), userID, tenantID); err != nil {
		logger.Err(err).Str("tenant_id", tenantID).Msg("Failed to accept invitation")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Invitation accepted"})
}

// RejectTenantInvitation rejects a pending invitation
// POST /api/v1/users/me/tenants/{tenantId}/reject
func (h *TenantMembershipHandler) RejectTenantInvitation(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	userID := c.GetString(auth.AUTH_USER_ID)
	if userID == "" {
		c.JSON(http.StatusUnauthorized, helpers.ErrorStringResponse("no authenticated user on the request"))
		return
	}

	tenantID := c.Param("tenantId")
	if tenantID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "tenant_id is required"})
		return
	}

	if err := h.membershipService.RejectInvitation(c.Request.Context(), userID, tenantID); err != nil {
		logger.Err(err).Str("tenant_id", tenantID).Msg("Failed to reject invitation")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}

	c.Status(http.StatusNoContent)
}

// managedTenant is the tenant the path names, when the caller may manage its
// members (office#421). These routes sit outside the path gate of the auth
// middleware, so this is the only check: an administrator acts on the tenant of
// their session, a global ADMIN or SUPER_ADMIN on any. An API token manages no
// users, as on /api/v1/users.
func (h *TenantMembershipHandler) managedTenant(c *gin.Context) (string, bool) {
	tenantID := c.Param("tenantId")
	_, isAPIToken := c.Get("api_token")
	isGlobal := auth.IsSuperAdmin(c) || auth.IsAdmin(c)
	isOwn := tenantID != "" && tenantID == c.GetString(auth.AUTH_TENANT_ID_KEY)
	if isAPIToken || !(isGlobal || (isOwn && auth.HasAdminPrivileges(c))) {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Warn().Str("tenant_id", tenantID).Msg("Refused: caller may not manage this tenant's members")
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("not allowed to manage the members of this tenant"))
		return "", false
	}
	return tenantID, true
}

// mayActOnMember refuses a target who holds a role the caller could not grant.
func (h *TenantMembershipHandler) mayActOnMember(c *gin.Context, tenantID, userID string) bool {
	m, err := h.store.GetSharedUserTenantMembership(c, repository.GetSharedUserTenantMembershipParams{
		UserID: userID, TenantID: tenantID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return true
	}
	if err != nil {
		logCtxErr(c, err).Str("tenant_id", tenantID).Msg("Failed to read the member's roles")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	if err := auth.HasRightsForRoles(c, toRoles(m.Roles)); err != nil {
		c.JSON(http.StatusForbidden, helpers.ErrorResponse(err))
		return false
	}
	return true
}

// maxMembersPage is the longest page of members or users.
const maxMembersPage = 100

func queryInt32(c *gin.Context, name string) *int32 {
	n, err := strconv.ParseInt(c.Query(name), 10, 32)
	if err != nil {
		return nil
	}
	v := int32(n)
	return &v
}

// ListTenantMembers returns a page of the active members of a tenant (requires ADMIN role)
// GET /api/v1/tenants/{tenantId}/members?page=1&pageSize=100
//
// X-Total-Count says how many there are in all.
func (h *TenantMembershipHandler) ListTenantMembers(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, ok := h.managedTenant(c)
	if !ok {
		return
	}

	paging := helpers.GetPagingSQL(helpers.PagingRequest{
		MaxPageSize:     maxMembersPage,
		DefaultPageSize: maxMembersPage,
		Page:            queryInt32(c, "page"),
		PageSize:        queryInt32(c, "pageSize"),
	})
	members, total, err := h.membershipService.ListMembers(c.Request.Context(), tenantID, paging.PageSize, paging.Offset)
	if err != nil {
		logger.Err(err).Msg("Failed to get tenant members")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(total, 10))
	c.JSON(http.StatusOK, members)
}

// InviteUserToTenant invites a user to join the tenant (requires ADMIN role)
// POST /api/v1/tenants/{tenantId}/members
func (h *TenantMembershipHandler) InviteUserToTenant(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, ok := h.managedTenant(c)
	if !ok {
		return
	}

	inviterID := c.GetString(auth.AUTH_USER_ID)
	if inviterID == "" {
		c.JSON(http.StatusUnauthorized, helpers.ErrorStringResponse("no authenticated user on the request"))
		return
	}

	var req struct {
		Email string   `json:"email" binding:"required,email"`
		Roles []string `json:"roles" binding:"required,min=1,dive,oneof=USER CUSTOMER_ADMIN"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}

	if helpers.AbortIfRefused(c, sharedservice.CheckEmail(req.Email)) {
		return
	}

	// Built here, not in the service: the accept link needs the request's host
	// and scheme to land on the right tenant subdomain, which only the HTTP layer
	// knows. Mirrors how sendTenantAddedEmail already receives its URL.
	acceptURL, urlErr := buildTenantURL(c, "/invitations", "")
	if urlErr != nil {
		logger.Warn().Err(urlErr).Msg("Could not build the invitation URL; inviting without an email link")
	}

	m, email, err := h.membershipService.InviteUserReportingEmail(c.Request.Context(), req.Email, tenantID, toRoles(req.Roles), inviterID, acceptURL)
	if auth.AbortIfSignInRefused(c, err) {
		return
	}
	if err != nil {
		logger.Err(err).Str("tenant_id", tenantID).Msg("Failed to invite user")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}
	emailErr := email.Error
	if emailErr != nil && urlErr != nil {
		emailErr = fmt.Errorf("%w: %v", emailErr, urlErr)
	}

	c.JSON(http.StatusCreated, invitationResponse{CoreUserTenantMembership: m, emailOutcome: emailOutcomeOf(emailErr)})
}

// invitationResponse is the membership row plus whether the invitee was told.
type invitationResponse struct {
	repository.CoreUserTenantMembership
	emailOutcome
}

// UpdateMemberRole updates a member's role in the tenant (requires ADMIN role)
// PATCH /api/v1/tenants/{tenantId}/members/{userId}
func (h *TenantMembershipHandler) UpdateMemberRole(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, ok := h.managedTenant(c)
	if !ok {
		return
	}
	userID := c.Param("userId")

	var req struct {
		Role string `json:"role" binding:"required,oneof=USER CUSTOMER_ADMIN"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}

	if !h.mayActOnMember(c, tenantID, userID) {
		return
	}
	if err := h.membershipService.UpdateMemberRoles(c.Request.Context(), tenantID, userID, toRoles([]string{req.Role})); err != nil {
		if auth.AbortIfSignInRefused(c, err) {
			return
		}
		logger.Err(err).Str("tenant_id", tenantID).Msg("Failed to update member role")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Member role updated"})
}

// RemoveMemberFromTenant removes a member from the tenant (requires ADMIN role)
// DELETE /api/v1/tenants/{tenantId}/members/{userId}
func (h *TenantMembershipHandler) RemoveMemberFromTenant(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, ok := h.managedTenant(c)
	if !ok {
		return
	}
	userID := c.Param("userId")

	if userID == c.GetString(auth.AUTH_USER_ID) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("Cannot remove self from tenant"))
		return
	}
	if !h.mayActOnMember(c, tenantID, userID) {
		return
	}
	if err := h.membershipService.RemoveMember(c.Request.Context(), tenantID, userID); err != nil {
		if auth.AbortIfSignInRefused(c, err) {
			return
		}
		logger.Err(err).Str("tenant_id", tenantID).Msg("Failed to remove member")
		c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
		return
	}

	c.Status(http.StatusNoContent)
}

// toRoles converts the wire's validated role strings to typed roles. The binding
// tag already restricts the set, so an unknown value cannot reach here.
func toRoles(in []string) []core.Role {
	out := make([]core.Role, 0, len(in))
	for _, r := range in {
		out = append(out, core.Role(r))
	}
	return out
}
