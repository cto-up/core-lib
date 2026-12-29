package core

import (
	"errors"
	"net/http"
	"slices"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/service"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// A member's data-protection rights, exercised by an administrator on their
// behalf: the same Export, Leave and ScheduleDeletion the member reaches from
// their Organizations page, behind the user handlers' guards.
//
// Leaving concerns the administrator's tenant only, so it is always theirs to
// do. Export and closure reach every organization the person belongs to, so a
// tenant ADMIN may do them only for somebody who belongs to no other active
// tenant; a SUPER_ADMIN may always.

const (
	exportResource  = "core.user_export"
	erasureResource = "core.member_erasure"
)

var (
	msgOtherTenants = "This person also belongs to another organization; this would reach their account there too, which is not yours to change. A platform administrator can do it."
	msgScheduled    = "This account is already scheduled for deletion."
	msgStillActive  = "Only a removed member can be erased. Remove them from the organization first."
)

// memberInScope resolves the tenant and applies the guards every on-behalf
// action shares. accountWide adds the other-tenants rule. The caller stops
// when it returns false.
func (o *userOps) memberInScope(c *gin.Context, scope TenantScope, userID string, accountWide bool) (scoped, bool) {
	if !o.refuseSelf(c, userID, "Use your own Organizations page for your own data") {
		return scoped{}, false
	}
	if !o.requireAdminPrivileges(c, "act on a member's data") {
		return scoped{}, false
	}
	target, ok := resolve(c, scope)
	if !ok {
		return scoped{}, false
	}
	if target.id == "" {
		c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("a tenant is required"))
		return scoped{}, false
	}
	return target, o.mayActOnMember(c, target.id, userID, accountWide)
}

// mayActOnMember reports whether to continue: the person is an active member
// of the tenant and does not outrank the caller. accountWide, for an action
// that reaches beyond the tenant, also refuses a member of other tenants.
func (o *userOps) mayActOnMember(c *gin.Context, tenantID, userID string, accountWide bool) bool {
	logger := util.GetLoggerFromCtx(c.Request.Context())

	isMember, err := o.store.IsUserMemberOfTenant(c, repository.IsUserMemberOfTenantParams{
		UserID: userID, TenantID: tenantID,
	})
	if err != nil {
		logger.Err(err).Msg("failed to check user membership")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	if !isMember {
		c.JSON(http.StatusNotFound, helpers.ErrorStringResponse("user not found in this tenant"))
		return false
	}
	if !o.refuseIfTargetOutranks(c, tenantID, userID) {
		return false
	}
	if !o.refuseIfAgentUser(c, userID) {
		return false
	}
	if !o.refuseIfPlatformAdmin(c, userID) {
		return false
	}

	if accountWide && !auth.IsSuperAdmin(c) {
		err := access.CheckUserNotActiveInOtherTenants(c, o.store, userID, tenantID)
		var blocked *access.ErrUserActiveInOtherTenants
		switch {
		case errors.As(err, &blocked):
			// Names of the other organizations stay out: they are not this
			// tenant's to know.
			c.JSON(http.StatusConflict, core.MemberActionRefusal{Reason: core.MemberOfOtherTenants, Message: msgOtherTenants})
			return false
		case err != nil:
			logger.Err(err).Msg("failed to check active tenant memberships")
			c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
			return false
		}
	}
	return true
}

// refuseIfAgentUser reports whether to continue: an agent user has no personal
// data to export, and goes through its own route.
func (o *userOps) refuseIfAgentUser(c *gin.Context, userID string) bool {
	err := access.RefuseAgentUser(c, o.store, userID)
	if err == nil {
		return true
	}
	if !errors.Is(err, access.ErrAgentUser) {
		logCtxErr(c, err).Msg("failed to read the member's kind")
	}
	c.JSON(membershipErrorStatus(err), helpers.ErrorResponse(err))
	return false
}

// refuseIfPlatformAdmin reports whether to continue. Tenant roles say nothing
// about a platform administrator.
func (o *userOps) refuseIfPlatformAdmin(c *gin.Context, userID string) bool {
	if auth.IsSuperAdmin(c) {
		return true
	}
	user, err := o.store.GetSharedUserByID(c, userID)
	if err != nil {
		logCtxErr(c, err).Msg("failed to get user")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return false
	}
	if slices.Contains(user.Roles, string(core.SUPERADMIN)) {
		c.JSON(http.StatusForbidden, helpers.ErrorStringResponse("caller does not have rights over this user"))
		return false
	}
	return true
}

func (o *userOps) lifecycle() *service.MembershipLifecycleService {
	return service.NewMembershipLifecycleService(o.store, o.authProvider)
}

func (o *userOps) exportMemberData(c *gin.Context, scope TenantScope, userID string) {
	target, ok := o.memberInScope(c, scope, userID, true)
	if !ok {
		return
	}
	export, err := o.lifecycle().Export(c.Request.Context(), userID)
	if err != nil {
		logCtxErr(c, err).Msg("member export failed")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	access.RecordPersonalDataAccess(c, access.PersonalDataAccess{
		TenantID:      target.id,
		ActorUserID:   c.GetString(auth.AUTH_USER_ID),
		SubjectUserID: userID,
		Resource:      exportResource,
	})
	c.Header("Content-Disposition", `attachment; filename="member-data.json"`)
	c.JSON(http.StatusOK, export)
}

func (o *userOps) memberLeavePreview(c *gin.Context, scope TenantScope, userID string) {
	target, ok := o.memberInScope(c, scope, userID, false)
	if !ok {
		return
	}
	preview, err := o.lifecycle().LeavePreview(c.Request.Context(), userID, target.id)
	if err != nil {
		if errors.Is(err, service.ErrNoActiveMembership) {
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		logCtxErr(c, err).Msg("member leave preview failed")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	c.JSON(http.StatusOK, preview)
}

func (o *userOps) leaveTenantForMember(c *gin.Context, scope TenantScope, userID string) {
	target, ok := o.memberInScope(c, scope, userID, false)
	if !ok {
		return
	}
	var req core.LeaveTenantRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
			return
		}
	}

	lifecycle := o.lifecycle()
	if _, err := lifecycle.Leave(c.Request.Context(), userID, target.id, req); err != nil {
		if helpers.AbortIfRefused(c, err) {
			return
		}
		switch {
		case errors.Is(err, service.ErrNoActiveMembership):
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
		case errors.Is(err, service.ErrDecisionsOutstanding):
			preview, previewErr := lifecycle.LeavePreview(c.Request.Context(), userID, target.id)
			if previewErr != nil {
				c.JSON(http.StatusConflict, helpers.ErrorResponse(err))
				return
			}
			c.JSON(http.StatusConflict, preview)
		default:
			logCtxErr(c, err).Msg("member leave failed")
			c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		}
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	logger.Info().
		Str("user_id", userID).Str("tenant_id", target.id).Str("caller_id", c.GetString(auth.AUTH_USER_ID)).
		Msg("member removed from the organization by an administrator")
	c.Status(http.StatusNoContent)
}

func (o *userOps) scheduleMemberAccountDeletion(c *gin.Context, scope TenantScope, userID string) {
	target, ok := o.memberInScope(c, scope, userID, true)
	if !ok {
		return
	}
	var req core.MemberAccountDeletionRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
			return
		}
	}

	closure := service.AdminClosure{TenantName: target.name}
	if req.Reason != nil {
		closure.Reason = *req.Reason
	}
	if tenant, err := o.store.GetTenantByTenantID(c, target.id); err == nil {
		closure.TenantName = tenant.Name
	}
	if url, err := buildTenantURL(c, "/user/me/organizations", target.subdomain); err == nil {
		closure.KeepURL = url
	}

	status, err := o.lifecycle().ScheduleDeletionByAdmin(c.Request.Context(), userID, closure)
	if helpers.AbortIfRefused(c, err) || auth.AbortIfSignInRefused(c, err) {
		return
	}
	if err != nil {
		if errors.Is(err, service.ErrDeletionScheduled) {
			c.JSON(http.StatusConflict, core.MemberActionRefusal{Reason: core.DeletionAlreadyScheduled, Message: msgScheduled})
			return
		}
		logCtxErr(c, err).Msg("member account closure failed")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	logger.Warn().
		Str("user_id", userID).Str("tenant_id", target.id).Str("caller_id", c.GetString(auth.AUTH_USER_ID)).
		Msg("account closure scheduled by an administrator")
	c.JSON(http.StatusOK, status)
}

// eraseRemovedMember has its own guards: memberInScope admits active members
// only, and this acts on removed ones. The rank check reads the removed row's
// roles, since erasing is at least as strong as removing.
func (o *userOps) eraseRemovedMember(c *gin.Context, scope TenantScope, userID string) {
	if !o.refuseSelf(c, userID, "Use your own Organizations page for your own data") {
		return
	}
	if !o.requireAdminPrivileges(c, "erase a member's data") {
		return
	}
	target, ok := resolve(c, scope)
	if !ok {
		return
	}
	if target.id == "" {
		c.JSON(http.StatusBadRequest, helpers.ErrorStringResponse("a tenant is required"))
		return
	}
	m, err := o.store.GetSharedUserTenantMembership(c, repository.GetSharedUserTenantMembershipParams{
		UserID: userID, TenantID: target.id,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		c.JSON(http.StatusNotFound, helpers.ErrorStringResponse("user not found in this tenant"))
		return
	}
	if err != nil {
		logCtxErr(c, err).Msg("failed to read membership")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}
	if m.Status != service.StatusInactive {
		c.JSON(http.StatusConflict, core.MemberActionRefusal{Reason: core.MemberStillActive, Message: msgStillActive})
		return
	}
	roles := make([]core.Role, len(m.Roles))
	for i, r := range m.Roles {
		roles[i] = core.Role(r)
	}
	if err := auth.HasRightsForRoles(c, roles); err != nil {
		c.JSON(http.StatusForbidden, helpers.ErrorResponse(err))
		return
	}
	if !o.refuseIfAgentUser(c, userID) {
		return
	}
	if !o.refuseIfPlatformAdmin(c, userID) {
		return
	}

	if err := o.lifecycle().EraseRemovedMember(c.Request.Context(), userID, target.id); err != nil {
		switch {
		case errors.Is(err, service.ErrNoMembership):
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
		case errors.Is(err, service.ErrMemberNotRemoved):
			c.JSON(http.StatusConflict, core.MemberActionRefusal{Reason: core.MemberStillActive, Message: msgStillActive})
		default:
			logCtxErr(c, err).Msg("member erasure failed")
			c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		}
		return
	}
	// Recorded after the purge, which would otherwise take this row with it.
	access.RecordPersonalDataAccess(c, access.PersonalDataAccess{
		TenantID:      target.id,
		ActorUserID:   c.GetString(auth.AUTH_USER_ID),
		SubjectUserID: userID,
		Resource:      erasureResource,
	})
	logger := util.GetLoggerFromCtx(c.Request.Context())
	logger.Warn().
		Str("user_id", userID).Str("tenant_id", target.id).Str("caller_id", c.GetString(auth.AUTH_USER_ID)).
		Msg("removed member's data erased by an administrator")
	c.Status(http.StatusNoContent)
}

// (POST /admin-api/v1/users/{userid}/erasure)
func (uh *UserAdminHandler) EraseRemovedMember(c *gin.Context, userid string) {
	uh.eraseRemovedMember(c, uh.SessionTenant, userid)
}

// (POST /superadmin-api/v1/tenants/{tenantid}/users/{userid}/erasure)
func (uh *UserSuperAdminHandler) EraseRemovedMemberFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.eraseRemovedMember(c, uh.ManagedTenant(tenantId), userid)
}

// (GET /admin-api/v1/users/{userid}/export)
func (uh *UserAdminHandler) ExportMemberData(c *gin.Context, userid string) {
	uh.exportMemberData(c, uh.SessionTenant, userid)
}

// (GET /admin-api/v1/users/{userid}/leave-preview)
func (uh *UserAdminHandler) GetMemberLeavePreview(c *gin.Context, userid string) {
	uh.memberLeavePreview(c, uh.SessionTenant, userid)
}

// (POST /admin-api/v1/users/{userid}/leave)
func (uh *UserAdminHandler) LeaveTenantForMember(c *gin.Context, userid string) {
	uh.leaveTenantForMember(c, uh.SessionTenant, userid)
}

// (POST /admin-api/v1/users/{userid}/deletion)
func (uh *UserAdminHandler) ScheduleMemberAccountDeletion(c *gin.Context, userid string) {
	uh.scheduleMemberAccountDeletion(c, uh.SessionTenant, userid)
}

// (GET /superadmin-api/v1/tenants/{tenantid}/users/{userid}/export)
func (uh *UserSuperAdminHandler) ExportMemberDataFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.exportMemberData(c, uh.ManagedTenant(tenantId), userid)
}

// (GET /superadmin-api/v1/tenants/{tenantid}/users/{userid}/leave-preview)
func (uh *UserSuperAdminHandler) GetMemberLeavePreviewFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.memberLeavePreview(c, uh.ManagedTenant(tenantId), userid)
}

// (POST /superadmin-api/v1/tenants/{tenantid}/users/{userid}/leave)
func (uh *UserSuperAdminHandler) LeaveTenantForMemberFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.leaveTenantForMember(c, uh.ManagedTenant(tenantId), userid)
}

// (POST /superadmin-api/v1/tenants/{tenantid}/users/{userid}/deletion)
func (uh *UserSuperAdminHandler) ScheduleMemberAccountDeletionFromSuperAdmin(c *gin.Context, tenantId uuid.UUID, userid string) {
	uh.scheduleMemberAccountDeletion(c, uh.ManagedTenant(tenantId), userid)
}
