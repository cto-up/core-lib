package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// The tenant settings that refuse a session without a second factor (office#1421).
const (
	SettingMFARequired          = "auth.mfa.required"
	SettingMFARequiredForAdmins = "auth.mfa.required_for_admins"
)

// IsSecondFactorSetting reports whether name is one of them.
func IsSecondFactorSetting(name string) bool {
	return name == SettingMFARequired || name == SettingMFARequiredForAdmins
}

type tenantSettings interface {
	membershipReader
	ListTenantConfigValues(ctx context.Context, arg repository.ListTenantConfigValuesParams) ([]repository.ListTenantConfigValuesRow, error)
	GetSharedUserByID(ctx context.Context, id string) (repository.CoreUser, error)
}

var secondFactorSettings atomic.Pointer[tenantSettings]

// SetSecondFactorSettings is where a tenant's second-factor settings are read.
// Without it none is required.
func SetSecondFactorSettings(s tenantSettings) { secondFactorSettings.Store(&s) }

// What someone who must still add a second factor can reach: who they are,
// which organizations they can switch to, and adding one.
var openWithoutSecondFactor = map[string]bool{
	"/api/v1/me":                       true,
	"/api/v1/me/profile":               true,
	"/api/v1/me/preferences":           true,
	"/api/v1/users/me/tenants":         true,
	"/api/v1/users/me/tenants/pending": true,
}

// admitSecondFactor applies the tenant's settings to a session. It writes the
// response and returns false when the request must stop.
func admitSecondFactor(c *gin.Context, provider auth.AuthProvider, user *auth.AuthenticatedUser) bool {
	settings := secondFactorSettings.Load()
	tenantID := c.GetString(auth.AUTH_TENANT_ID_KEY)
	if settings == nil || tenantID == "" || user.GaveSecondFactor() {
		return true
	}
	reader, ok := provider.(auth.SecondFactorReader)
	if !ok {
		return true
	}
	path := c.Request.URL.Path
	if strings.HasPrefix(path, "/api/v1/mfa/") || (c.Request.Method == http.MethodGet && openWithoutSecondFactor[path]) {
		return true
	}
	required, err := secondFactorRequired(c.Request.Context(), *settings, tenantID, func() (bool, error) {
		return administers(user.Claims), nil
	})
	if err == nil && !required {
		return true
	}
	var info *auth.AALInfo
	if err == nil {
		info, err = reader.GetSessionAALInfo(c)
	}
	switch {
	case err != nil:
		// Unknown is not "not required".
		log.Err(err).Str("tenant_id", tenantID).Msg("second factor: could not tell whether it is required or given")
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{
			"status": http.StatusServiceUnavailable, "message": "Your sign-in could not be checked; try again",
		})
	case info.Available == "aal2":
		c.AbortWithStatusJSON(http.StatusForbidden, auth.NewAuthError(auth.ErrorCodeSessionAAL2Required, "Your organization requires your second factor"))
	default:
		c.AbortWithStatusJSON(http.StatusForbidden, auth.NewAuthError(auth.ErrorCodeMFARequired, "Your organization requires a second factor. Add one on your Security page."))
	}
	return false
}

// SecondFactorRequiredOf says whether tenantID asks userID for a second factor,
// with the roles they hold now. It is for a door that no session middleware
// guards, such as an app over MCP. An error is not "not required".
func SecondFactorRequiredOf(ctx context.Context, tenantID, userID string) (bool, error) {
	settings := secondFactorSettings.Load()
	if settings == nil {
		return false, nil
	}
	return secondFactorRequired(ctx, *settings, tenantID, func() (bool, error) {
		return administersNow(ctx, *settings, tenantID, userID)
	})
}

func secondFactorRequired(ctx context.Context, settings tenantSettings, tenantID string, administers func() (bool, error)) (bool, error) {
	rows, err := settings.ListTenantConfigValues(ctx, repository.ListTenantConfigValuesParams{
		TenantID: tenantID, Names: []string{SettingMFARequired, SettingMFARequiredForAdmins},
	})
	if err != nil {
		return false, fmt.Errorf("read the second-factor settings: %w", err)
	}
	forAdmins := false
	for _, row := range rows {
		if !isOn(row.Value.String) {
			continue
		}
		if row.Name == SettingMFARequired {
			return true, nil
		}
		forAdmins = true
	}
	if !forAdmins {
		return false, nil
	}
	return administers()
}

func administersNow(ctx context.Context, settings tenantSettings, tenantID, userID string) (bool, error) {
	roles, _, err := MembershipRoleResolver(settings)(ctx, tenantID, userID)
	if err != nil {
		return false, fmt.Errorf("read the member's roles: %w", err)
	}
	user, err := settings.GetSharedUserByID(ctx, userID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read the platform roles: %w", err)
	}
	claims := map[string]interface{}{}
	for _, role := range append(slices.Clone(roles), user.Roles...) {
		claims[role] = true
	}
	return administers(claims), nil
}

// isOn reads a value written before the settings took only true or false: one
// that is not clearly off is on.
func isOn(value string) bool {
	value = strings.TrimSpace(value)
	on, err := strconv.ParseBool(value)
	return on || (err != nil && value != "")
}

func administers(claims map[string]interface{}) bool {
	for _, role := range []core.Role{core.SUPERADMIN, core.ADMIN, core.CUSTOMERADMIN} {
		if claims[string(role)] == true {
			return true
		}
	}
	return claims[auth.ACTING_RESELLER] == true
}
