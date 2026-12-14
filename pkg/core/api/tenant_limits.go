package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
)

const (
	maxDisplayNameChars   = 50
	maxProfileValuesChars = 2000
	maxTenantFeatures     = 100
	maxFeatureNameChars   = 50
	maxLicenseCodeChars   = 100
)

// tenantColor is what the theme reads: #rgb, #rrggbb, or "222 47% 11%".
var tenantColor = regexp.MustCompile(`^(#([0-9a-fA-F]{3}|[0-9a-fA-F]{6})|\d{1,3}(\.\d{1,4})? \d{1,3}(\.\d{1,4})?% \d{1,3}(\.\d{1,4})?%)$`)

func checkTenantProfile(p, current subentity.TenantProfile) error {
	if err := inputlimit.NoHidden(p.DisplayName, p.Values); err != nil {
		return err
	}
	if err := inputlimit.TextEdit("displayName", p.DisplayName, current.DisplayName, maxDisplayNameChars); err != nil {
		return err
	}
	if err := inputlimit.TextEdit("values", p.Values, current.Values, maxProfileValuesChars); err != nil {
		return err
	}
	if err := checkColors("lightColors", p.LightColors, current.LightColors); err != nil {
		return err
	}
	return checkColors("darkColors", p.DarkColors, current.DarkColors)
}

func checkColors(field string, colors, current core.ColorSchema) error {
	sent, err := colorMap(colors)
	if err != nil {
		return err
	}
	stored, err := colorMap(current)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(sent)) {
		if v := sent[name]; v != "" && v != stored[name] && !tenantColor.MatchString(v) {
			return inputlimit.InvalidFormatError{Field: field + "." + name, Rule: "must be a colour such as #1e40af"}
		}
	}
	return nil
}

func colorMap(c core.ColorSchema) (map[string]string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	var m map[string]string
	return m, json.Unmarshal(raw, &m)
}

// knownTenantFeatures is what the app registered.
var knownTenantFeatures map[string]bool

// RegisterTenantFeatures names the features an organisation may be given; any
// other is then refused. An app that names none only gets a cap on their number
// and length. Call it at start, before the server answers.
func RegisterTenantFeatures(names ...string) {
	if knownTenantFeatures == nil {
		knownTenantFeatures = map[string]bool{}
	}
	for _, n := range names {
		knownTenantFeatures[n] = true
	}
}

func checkTenantFeatures(features, current subentity.TenantFeatures) error {
	if len(features) > len(current) {
		if err := inputlimit.Items("features", len(features), maxTenantFeatures); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(features)) {
		if _, stored := current[name]; stored {
			continue
		}
		if err := inputlimit.NoHidden(name); err != nil {
			return err
		}
		if err := inputlimit.Text("features", name, maxFeatureNameChars); err != nil {
			return err
		}
		if len(knownTenantFeatures) > 0 && !knownTenantFeatures[name] {
			return inputlimit.InvalidFormatError{Field: "features", Rule: fmt.Sprintf("holds %q, which is not a feature of this application", name)}
		}
	}
	return nil
}

func checkLicenseCodes(licenses, current subentity.TenantFeatureLicenses) error {
	for _, feature := range slices.Sorted(maps.Keys(licenses)) {
		code := licenses[feature].Code
		if err := inputlimit.NoHidden(code); err != nil {
			return err
		}
		if err := inputlimit.TextEdit("code", code, current[feature].Code, maxLicenseCodeChars); err != nil {
			return err
		}
	}
	return nil
}
