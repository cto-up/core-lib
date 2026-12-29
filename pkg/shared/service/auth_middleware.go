package service

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/shared/access"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/auth/kratos"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

const (
	// Header key for API tokens
	XApiKeyHeader = "X-Api-Key"
)

var mutatingMethods = []string{"POST", "PUT", "PATCH", "DELETE"}

// AuthMiddleware combines both API token and provider-based authentication
type AuthMiddleware struct {
	authProvider auth.AuthProvider
	apiToken     *ClientApplicationService
	lastSeen     *LastSeenRecorder
}

// NewAuthMiddleware creates a new combined authentication middleware.
// lastSeen may be nil, which disables activity stamping.
func NewAuthMiddleware(
	authProvider auth.AuthProvider,
	apiToken *ClientApplicationService,
	lastSeen *LastSeenRecorder,
) *AuthMiddleware {
	return &AuthMiddleware{
		authProvider: authProvider,
		apiToken:     apiToken,
		lastSeen:     lastSeen,
	}
}

// MiddlewareFunc implements OR authentication logic
func (am *AuthMiddleware) MiddlewareFunc() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(auth.REQUEST_URL_PATH, c.Request.URL.Path)
		promoteUpgradeQueryToken(c)
		// Skip auth for public endpoints
		if strings.HasPrefix(c.Request.URL.Path, "/public") {
			c.Next()
			return
		}

		// Check for API token first
		// API token auth is only valid for non-user-management endpoints
		if strings.HasPrefix(c.Request.URL.Path, "/api/v1/users/by-email") ||
			(!strings.HasPrefix(c.Request.URL.Path, "/api/v1/users") &&
				!strings.HasPrefix(c.Request.URL.Path, "/admin-api") &&
				!strings.HasPrefix(c.Request.URL.Path, "/superadmin-api")) {

			// X-Api-Key header based authentication can only perform for non-user-management endpoints
			token := c.GetHeader(XApiKeyHeader)
			if token != "" {
				tokenRow, err := am.apiToken.VerifyAPIToken(c, token)
				if errors.Is(err, pgx.ErrNoRows) {
					c.JSON(http.StatusForbidden, gin.H{
						"status":  http.StatusForbidden,
						"message": "Invalid API token",
					})
					c.Abort()
					return
				}
				if err != nil {
					abortTokenUnread(c, err)
					return
				}
				// A token acts only in the scope it was issued for: a tenant's
				// token on that tenant's host, a global token on the root domain.
				if tokenRow.TenantID.String != c.GetString(auth.AUTH_TENANT_ID_KEY) {
					c.JSON(http.StatusForbidden, gin.H{
						"status":  http.StatusForbidden,
						"message": "API token does not belong to this tenant",
					})
					c.Abort()
					return
				}
				admitted, err := am.apiToken.creatorAdmitted(c.Request.Context(), tokenRow)
				if err != nil {
					abortTokenUnread(c, err)
					return
				}
				if !admitted {
					c.JSON(http.StatusForbidden, gin.H{
						"status":  http.StatusForbidden,
						"message": "The person who created this API token is no longer a member of this tenant",
					})
					c.Abort()
					return
				}
				// Scopes bound what a token may do whatever its creator's roles
				// grant: only a write or admin token may change anything.
				if util.Contains(mutatingMethods, c.Request.Method) &&
					!util.Contains(tokenRow.Scopes, "write") && !util.Contains(tokenRow.Scopes, "admin") {
					c.JSON(http.StatusForbidden, gin.H{
						"status":  http.StatusForbidden,
						"message": "API token lacks the write scope",
					})
					c.Abort()
					return
				}
				c.Set("api_token", tokenRow)
				c.Set("api_token_scopes", tokenRow.Scopes)
				c.Set(auth.AUTH_USER_ID, tokenRow.CreatedBy)
				if err := am.setAPITokenPrincipal(c, tokenRow.TenantID.String, tokenRow.CreatedBy, tokenRow.Scopes, tokenRow.ID.String()); err != nil {
					// Not a refusal: the token is valid and its roles are
					// unknown, so the caller should retry, not rotate the token.
					log.Err(err).Str("tenant_id", tokenRow.TenantID.String).Msg("api token: could not resolve the creator's roles")
					c.JSON(http.StatusServiceUnavailable, gin.H{
						"status":  http.StatusServiceUnavailable,
						"message": err.Error(),
					})
					c.Abort()
					return
				}
				c.Next()
				return
			}
		}

		// Use provider-based authentication
		user, err := am.authProvider.VerifyToken(c)
		if err != nil {
			log.Err(err).Str("provider", am.authProvider.GetProviderName()).Msg("authentication failed")
			if auth.AbortIfSignInRefused(c, err) {
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{
				"status":  http.StatusUnauthorized,
				"message": http.StatusText(http.StatusUnauthorized),
			})
			c.Abort()
			return
		}

		// Store authenticated user info in context
		am.setAuthenticatedUser(c, user)
		auth.WriteSessionEnd(c, user)

		// Check role-based permissions
		if !am.checkPermissions(c, user) {
			c.Abort()
			return
		}
		if reader, ok := am.authProvider.(auth.SecondFactorReader); ok {
			auth.SetAALReader(c, reader)
		}
		if !admitSecondFactor(c, am.authProvider, user) {
			return
		}
		// Check AAL requirements
		if !am.checkAALRequirements(c) {
			c.Abort()
			return
		}

		// Only past every gate: a request that was rejected is not activity by
		// this user. Throttled and asynchronous, so it costs the request
		// nothing.
		am.lastSeen.Touch(c.Request.Context(), c.GetString(auth.AUTH_USER_ID))

		c.Next()
	}
}

// abortTokenUnread answers 503: the token may be good, so the caller retries
// rather than replace it.
func abortTokenUnread(c *gin.Context, err error) {
	log.Err(err).Str("tenant_id", c.GetString(auth.AUTH_TENANT_ID_KEY)).Msg("api token: could not be checked")
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"status":  http.StatusServiceUnavailable,
		"message": "The API token could not be checked; try again",
	})
	c.Abort()
}

// setAuthenticatedUser stores user info in gin context
func (am *AuthMiddleware) setAuthenticatedUser(c *gin.Context, user *auth.AuthenticatedUser) {
	c.Set(auth.AUTH_EMAIL, user.Email)
	c.Set(auth.AUTH_USER_ID, user.UserID)
	c.Set(auth.AUTH_CLAIMS, user.Claims)
	c.Set(auth.AUTH_IS_RESELLER, user.IsReseller)
	c.Set(auth.AUTH_IS_ACTING_RESELLER, user.IsActingReseller)

	// Set tenant context if available
	if user.TenantID != "" {
		c.Set(auth.AUTH_TENANT_ID_KEY, user.TenantID)
	}

	// Set tenant memberships for efficient middleware validation
	if len(user.TenantMemberships) > 0 {
		c.Set(auth.AUTH_TENANT_MEMBERSHIPS, user.TenantMemberships)
	}

	// Resolve and stash AccessScope for downstream modules. AUTH_CLAIMS must be
	// set above before the role-check helpers run, since they read claims off
	// the gin context.
	isAdmin := auth.IsAdmin(c) || auth.IsCustomerAdmin(c) || auth.IsSuperAdmin(c)
	isolate := user.TenantAllowSignUp && !isAdmin
	c.Set(auth.AUTH_ACCESS_SCOPE, auth.AccessScope{
		TenantID:      user.TenantID,
		UserID:        user.UserID,
		IsolateByUser: isolate,
	})

	// The session door's Principal (ADR 048 §B): roles from the claims, an
	// unscoped credential (nil Caps), and a browser that can step up.
	c.Request = c.Request.WithContext(access.WithPrincipal(c.Request.Context(), access.Principal{
		TenantID:       user.TenantID,
		UserID:         user.UserID,
		Email:          user.Email,
		Roles:          rolesFromClaims(user.Claims),
		ActingReseller: user.IsActingReseller,
		IsolateByUser:  isolate,
		StepUpPossible: true,
		Door:           access.DoorWeb,
	}))
}

// setAPITokenPrincipal is the X-Api-Key door (hub#237). A token carries no
// claims, so every auth.Is* gate refused it — even one an admin created. Its
// roles are now its creator's CURRENT roles in the token's tenant, read through
// the installed RoleResolver: an admin who is demoted takes their tokens down
// with them. Its Caps are the token's own scopes, and it cannot step up.
//
// A failed role read is returned rather than treated as "no roles": answering
// 403 for a database outage tells the caller its token is wrong.
func (am *AuthMiddleware) setAPITokenPrincipal(c *gin.Context, tenantID, createdBy string, scopes []string, tokenID string) error {
	roles, isolate, err := access.ResolveRoles(c.Request.Context(), tenantID, createdBy)
	if err != nil {
		return fmt.Errorf("could not resolve the API token creator's roles: %w", err)
	}
	claims := make(map[string]interface{}, len(roles))
	for _, r := range roles {
		claims[r] = true
	}
	c.Set(auth.AUTH_CLAIMS, claims)
	if scopes == nil {
		scopes = []string{}
	}
	c.Request = c.Request.WithContext(access.WithPrincipal(c.Request.Context(), access.Principal{
		TenantID:      tenantID,
		UserID:        createdBy,
		Roles:         roles,
		IsolateByUser: isolate,
		Caps:          scopes,
		AAL:           "aal1",
		Door:          access.DoorAPIKey,
		KeyID:         tokenID,
	}))
	return nil
}

// rolesFromClaims lists the tenant roles a session's claims grant.
func rolesFromClaims(claims map[string]interface{}) []string {
	var roles []string
	for _, r := range []string{access.RoleSuperAdmin, access.RoleAdmin, access.RoleCustomerAdmin} {
		if claims[r] == true {
			roles = append(roles, r)
		}
	}
	return roles
}

// checkPermissions validates role-based access control
func (am *AuthMiddleware) checkPermissions(c *gin.Context, user *auth.AuthenticatedUser) bool {
	claims := user.Claims

	// Self-service is exempt from the admin gate below, which exists to stop one
	// user mutating another. Without this the whole self-service lifecycle is
	// reachable only by admins — that is, by nobody who needs it.
	// Only admin users can alter users
	if !isSelfService(c.Request.URL.Path) &&
		strings.HasPrefix(c.Request.URL.Path, "/api/v1/users") &&
		util.Contains(mutatingMethods, c.Request.Method) {

		if claims[string(core.SUPERADMIN)] == true || claims[string(core.ADMIN)] == true || claims[string(core.CUSTOMERADMIN)] == true || claims[string(auth.ACTING_RESELLER)] == true {
			return true
		}
		c.JSON(http.StatusForbidden, gin.H{
			"status":  http.StatusForbidden,
			"message": "Need to be an ADMIN to perform such operation",
		})
		c.Abort()
		return false
	}

	// Admin API access
	if strings.HasPrefix(c.Request.URL.Path, "/admin-api") {
		if claims[string(core.SUPERADMIN)] == true || claims[string(core.ADMIN)] == true {
			return true
		}
		c.JSON(http.StatusForbidden, gin.H{
			"status":  http.StatusForbidden,
			"message": "Need to be an ADMIN or SUPER_ADMIN to perform such operation",
		})
		c.Abort()
		return false
	}

	// Super admin API access
	if strings.HasPrefix(c.Request.URL.Path, "/superadmin-api") {
		if claims[string(core.SUPERADMIN)] == true {
			return true
		}
		// Allow TENANT_IS_RESELLER if tenant is a reseller for tenant-related operations
		if claims[string(auth.TENANT_IS_RESELLER)] == true {
			if strings.HasPrefix(c.Request.URL.Path, "/superadmin-api/v1/tenant") {
				return true
			}
		}
		c.JSON(http.StatusForbidden, gin.H{
			"status":  http.StatusForbidden,
			"message": "Need to be a SUPER_ADMIN to perform such operation",
		})
		c.Abort()
		return false
	}

	return true
}

// checkAALRequirements: a write to the administration takes a recent second
// factor, so an administrator needs one. On their own account a person gives
// it only when they have one.
func (am *AuthMiddleware) checkAALRequirements(c *gin.Context) bool {
	if _, ok := am.authProvider.(*kratos.KratosAuthProvider); !ok {
		return true
	}
	path := c.Request.URL.Path
	if !util.Contains(mutatingMethods, c.Request.Method) {
		return true
	}
	if isSelfService(path) {
		return auth.RequireSecondFactorIfAny(c, am.authProvider)
	}
	if strings.HasPrefix(path, "/api/v1/users") ||
		strings.HasPrefix(path, "/admin-api") ||
		strings.HasPrefix(path, "/superadmin-api") {
		return auth.RequireRecentSecondFactor(c, am.authProvider)
	}
	return true
}

// isSelfService: everything under /api/v1/users/me acts on the CALLER,
// resolved from the session and never from the path (ADR 040).
func isSelfService(path string) bool {
	return path == "/api/v1/users/me" || strings.HasPrefix(path, "/api/v1/users/me/")
}

// GetAuthenticatedUser retrieves the authenticated user from context
func GetAuthenticatedUser(c *gin.Context) *auth.AuthenticatedUser {
	email, _ := c.Get(auth.AUTH_EMAIL)
	userID, _ := c.Get(auth.AUTH_USER_ID)
	claims, _ := c.Get(auth.AUTH_CLAIMS)
	tenantID, _ := c.Get(auth.AUTH_TENANT_ID_KEY)
	tenantMemberships, _ := c.Get(auth.AUTH_TENANT_MEMBERSHIPS)

	emailStr, _ := email.(string)
	userIDStr, _ := userID.(string)
	claimsMap, _ := claims.(map[string]interface{})
	tenantIDStr, _ := tenantID.(string)
	tenantMembershipsSlice, _ := tenantMemberships.([]auth.TenantMembership)

	return &auth.AuthenticatedUser{
		UserID:            userIDStr,
		Email:             emailStr,
		Claims:            claimsMap,
		TenantID:          tenantIDStr,
		TenantMemberships: tenantMembershipsSlice,
	}
}
