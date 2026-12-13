package config

import (
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
)

// The name column of core_global_configs and core_tenant_configs.
const maxConfigNameChars = 50

func checkConfig(name string, value *string) error {
	if err := inputlimit.NoHidden(name); err != nil {
		return err
	}
	if value != nil {
		if err := inputlimit.NoHidden(*value); err != nil {
			return err
		}
	}
	return inputlimit.Text("name", name, maxConfigNameChars)
}
