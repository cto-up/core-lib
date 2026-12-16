package service

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/jackc/pgx/v5/pgtype"
)

// MaxLocaleLength is the longest interface language tag a profile keeps (office#908).
const MaxLocaleLength = 10

// maxEchoedValue bounds how much of a refused value the refusal repeats.
const maxEchoedValue = 32

var (
	themes        = []string{"light", "dark", "system"}
	localePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,8})*$`)
)

// PreferenceError is a theme or locale the profile cannot keep.
type PreferenceError struct {
	Field, Value, Allowed string
}

func (e PreferenceError) Error() string {
	return fmt.Sprintf("%s %q is not allowed: %s. Nothing was saved.", e.Field, e.Value, e.Allowed)
}

func refusePreference(field, value, allowed string) error {
	if utf8.RuneCountInString(value) > maxEchoedValue {
		value = string([]rune(value)[:maxEchoedValue]) + "…"
	}
	return PreferenceError{Field: field, Value: value, Allowed: allowed}
}

func checkPreferences(p core.MePreferences) error {
	if p.Theme != nil && !slices.Contains(themes, string(*p.Theme)) {
		return refusePreference("theme", string(*p.Theme), "light, dark or system")
	}
	if p.Locale != nil {
		l := *p.Locale
		if n := utf8.RuneCountInString(l); n > MaxLocaleLength {
			return refusePreference("locale", l, fmt.Sprintf("a language tag of at most %d characters; this one has %d", MaxLocaleLength, n))
		}
		if !localePattern.MatchString(l) {
			return refusePreference("locale", l, "a language tag such as fr or en-US")
		}
	}
	return nil
}

// SetPreferences stores the user's theme and interface language; an omitted
// one is left as stored.
func (uh *SharedUserService) SetPreferences(ctx context.Context, userID string, p core.MePreferences) (core.MePreferences, error) {
	if err := checkPreferences(p); err != nil {
		return core.MePreferences{}, err
	}
	params := repository.SetSharedPreferencesParams{ID: userID}
	if p.Theme != nil {
		params.Theme = pgtype.Text{String: string(*p.Theme), Valid: true}
	}
	if p.Locale != nil {
		params.Locale = pgtype.Text{String: *p.Locale, Valid: true}
	}
	row, err := uh.store.SetSharedPreferences(ctx, params)
	if err != nil {
		return core.MePreferences{}, fmt.Errorf("service.SetPreferences: %w", err)
	}
	out := core.MePreferences{Locale: nonEmpty(row.Locale)}
	if row.Theme != "" {
		t := core.MePreferencesTheme(row.Theme)
		out.Theme = &t
	}
	return out, nil
}

func profileTheme(theme string) *core.UserProfileSchemaTheme {
	if theme == "" {
		return nil
	}
	t := core.UserProfileSchemaTheme(theme)
	return &t
}
