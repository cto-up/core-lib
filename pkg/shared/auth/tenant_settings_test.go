package auth

import (
	"testing"
)

func TestCanEditTenantSettingsAllowsWhoeverRunsTheTenant(t *testing.T) {
	for _, role := range []string{"SUPER_ADMIN", "ADMIN", "CUSTOMER_ADMIN", "ACTING_RESELLER"} {
		t.Run(role, func(t *testing.T) {
			if !CanEditTenantSettings(contextWithClaims(map[string]interface{}{role: true})) {
				t.Fatalf("%s refused", role)
			}
		})
	}
}
