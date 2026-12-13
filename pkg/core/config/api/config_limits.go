package config

import (
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
)

// The columns of core_global_configs and core_tenant_configs.
const (
	maxConfigNameChars  = 50
	maxConfigValueChars = 255
)

func checkConfig(name string, value *string) error {
	v := ""
	if value != nil {
		v = *value
	}
	if err := inputlimit.NoHidden(name, v); err != nil {
		return err
	}
	if err := inputlimit.Text("name", name, maxConfigNameChars); err != nil {
		return err
	}
	return inputlimit.Text("value", v, maxConfigValueChars)
}
