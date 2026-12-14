package service

import (
	"context"
	"errors"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
	sqlservice "github.com/cto-up/core-lib/pkg/shared/sql"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ErrNotTenantMember answers a role change on someone who is not an active
// member of the tenant.
var ErrNotTenantMember = errors.New("not an active member of this tenant")

// TenantMembershipClaims is the claim that gives a person these roles in a
// tenant. It replaces their previous roles there and leaves other tenants alone.
func TenantMembershipClaims(tenantID string, roles []string) map[string]interface{} {
	return map[string]interface{}{
		auth.AUTH_TENANT_MEMBERSHIPS: map[string]interface{}{"tenant_id": tenantID, "roles": roles},
	}
}

// TenantUserStrategy handles operations for tenant users
type TenantUserStrategy struct {
	tenantID string
}

func (g *TenantUserStrategy) Strategy() StrategyType {
	return StrategyTypeTenant
}

func (g *TenantUserStrategy) CreateUser(c context.Context, authClient auth.AuthClient, qtx *repository.Queries, userRecord *auth.UserRecord, req core.NewUser, password *string) (repository.CoreUser, error) {
	claims := map[string]interface{}{}
	// For tenant-scoped users, add tenant_memberships to metadata_public which includes tenant_id and assigned roles
	claims["tenant_memberships"] = map[string]interface{}{
		"tenant_id": g.tenantID,
		"roles":     req.Roles,
	}
	user := repository.CoreUser{}
	err := authClient.SetCustomUserClaims(c, userRecord.UID, claims)
	if err != nil {
		return user, err
	}

	profile := subentity.UserProfile{
		Name: req.Name,
	}

	sharedUser, err := qtx.CreateSharedUserWithTenant(c,
		repository.CreateSharedUserWithTenantParams{
			ID:          userRecord.UID,
			Email:       req.Email,
			Profile:     profile,
			TenantRoles: convertToRoles(req.Roles),
			TenantID:    g.tenantID,
		})
	if err != nil {
		return user, err
	}
	user.CreatedAt = sharedUser.CreatedAt
	user.Email = sharedUser.Email
	user.ID = sharedUser.ID
	user.Profile = profile
	user.Roles = sharedUser.TenantRoles

	return user, err
}

func (g *TenantUserStrategy) UpdateUser(c context.Context, authClient auth.AuthClient, qtx *repository.Queries, req core.UpdateUserJSONRequestBody) error {
	claims := map[string]interface{}{}
	// For tenant-scoped users, add tenant_memberships to metadata_public which includes tenant_id and assigned roles
	claims["tenant_memberships"] = map[string]interface{}{
		"tenant_id": g.tenantID,
		"roles":     req.Roles,
	}
	err := authClient.SetCustomUserClaims(c, req.Id, claims)
	if err != nil {
		return err
	}
	_, err = qtx.UpdateSharedUserByTenant(c,
		repository.UpdateSharedUserByTenantParams{
			ID:          req.Id,
			Name:        req.Name,
			TenantRoles: convertToRoles(req.Roles),
			TenantID:    g.tenantID,
		})
	if err != nil {
		return err
	}
	return err
}
func (g *TenantUserStrategy) UpdateSharedProfile(ctx context.Context, store *db.Store, userID string, req subentity.UserProfile) error {
	_, err := store.UpdateSharedProfile(ctx, repository.UpdateSharedProfileParams{
		ID:      userID,
		Profile: req,
	})
	return err
}

func (g *TenantUserStrategy) ZonesOf(ctx context.Context, store *db.Store, userIDs []string) (map[string]string, error) {
	rows, err := store.ListSharedTimeZonesByTenant(ctx, repository.ListSharedTimeZonesByTenantParams{
		TenantID: g.tenantID,
		UserIds:  userIDs,
	})
	if err != nil {
		return nil, err
	}
	zones := make(map[string]string, len(rows))
	for _, r := range rows {
		zones[r.ID] = r.TimeZone
	}
	return zones, nil
}

func (g *TenantUserStrategy) ListUsers(c *gin.Context, store *db.Store, pagingSql sqlservice.PagingSQL, like pgtype.Text) ([]core.User, error) {
	// Query via user_tenant_memberships table (all statuses)
	memberships, err := store.ListSharedUsersByTenantAllStatuses(c, repository.ListSharedUsersByTenantAllStatusesParams{
		TenantID:     g.tenantID,
		Limit:        pagingSql.PageSize,
		Offset:       pagingSql.Offset,
		SearchPrefix: like,
	})
	if err != nil {
		return []core.User{}, err
	}

	// Convert memberships to users
	users := make([]core.User, len(memberships))
	for j, membership := range memberships {
		membershipStatus := membership.MembershipStatus
		user := core.User{
			Id:               membership.ID,
			Name:             membership.Profile.Name,
			Email:            membership.Email.String,
			Roles:            convertToRoleDTOs(membership.TenantRoles),
			CreatedAt:        &membership.CreatedAt,
			MembershipStatus: &membershipStatus,
			LastSeenAt:       timePtr(membership.LastSeenAt),
			Kind:             userKind(membership.Kind),
		}
		users[j] = user
	}

	return users, nil
}

// AssignRole grants a role to an active member, on the membership row and on
// the identity, which is the one access is decided from.
func (g *TenantUserStrategy) AssignRole(qtx *repository.Queries, c *gin.Context, authClient auth.AuthClient, tenantId string, userID string, role core.Role) error {
	if err := auth.HasRightsForRole(c, role); err != nil {
		return err
	}
	m, err := qtx.AddRoleToUserTenantMembership(c, repository.AddRoleToUserTenantMembershipParams{
		UserID: userID, TenantID: tenantId, Role: string(role),
	})
	return writeMemberRoles(c, qtx, authClient, tenantId, userID, m, err)
}

// UnAssignRole takes a role from an active member, on both sides as AssignRole.
func (g *TenantUserStrategy) UnAssignRole(qtx *repository.Queries, c *gin.Context, authClient auth.AuthClient, tenantId string, userID string, role core.Role) error {
	if err := auth.HasRightsForRole(c, role); err != nil {
		return err
	}
	m, err := qtx.RemoveRoleFromUserTenantMembership(c, repository.RemoveRoleFromUserTenantMembershipParams{
		UserID: userID, TenantID: tenantId, Role: string(role),
	})
	return writeMemberRoles(c, qtx, authClient, tenantId, userID, m, err)
}

// writeMemberRoles puts the changed membership's roles on the identity. No
// changed row means the roles were already right, or there is no membership;
// the former is still written, since the identity may have missed it.
func writeMemberRoles(ctx context.Context, qtx *repository.Queries, authClient auth.AuthClient, tenantID, userID string, m repository.CoreUserTenantMembership, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		m, err = qtx.GetSharedUserTenantMembership(ctx, repository.GetSharedUserTenantMembershipParams{
			UserID: userID, TenantID: tenantID,
		})
	}
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && m.Status != "active") {
		return ErrNotTenantMember
	}
	if err != nil {
		return err
	}
	return authClient.SetCustomUserClaims(ctx, userID, TenantMembershipClaims(tenantID, m.Roles))
}
