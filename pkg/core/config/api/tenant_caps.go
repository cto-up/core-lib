package config

import (
	"strconv"
	"strings"

	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/gin-gonic/gin"
)

type tenantCap struct {
	max  int
	unit string
}

var tenantCaps = map[string]tenantCap{}

// CapTenantSetting makes a tenant setting a whole number that only a super
// admin may set above max; unit names it, as in "bytes". The tenant's own
// administrators may set less, and keep or lower what a super admin gave
// them. Call it at boot, before serving.
func CapTenantSetting(name string, max int, unit string) {
	tenantCaps[name] = tenantCap{max: max, unit: unit}
}

// checkCap refuses a capped setting the caller may not write. stored reads
// the value it replaces, "" when there is none.
func checkCap(c *gin.Context, name string, value *string, stored func() (string, error)) error {
	limit, capped := tenantCaps[name]
	if !capped || value == nil || strings.TrimSpace(*value) == "" || auth.IsSuperAdmin(c) {
		return nil
	}
	n, err := settingNumber(*value)
	if err != nil {
		return inputlimit.InvalidFormatError{Field: name, Rule: "must be a whole number"}
	}
	if n <= limit.max {
		return nil
	}
	current, err := stored()
	if err != nil {
		return err
	}
	if was, err := settingNumber(current); err == nil && n <= was {
		return nil
	}
	return inputlimit.TooLargeError{Field: name, Size: n, Limit: limit.max, Unit: limit.unit, Advice: "Only a super admin can set more."}
}

func settingNumber(s string) (int, error) { return strconv.Atoi(strings.TrimSpace(s)) }
