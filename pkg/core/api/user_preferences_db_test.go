//go:build testutils

package core

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func preferencesOf(t *testing.T, me meCall) (any, any) {
	code, profile := me("profile", "")
	require.Equal(t, http.StatusOK, code)
	return profile["theme"], profile["locale"]
}

// office#908: saved on the profile, kept by a profile save, readable on the
// next device through GET /me/profile.
func TestMePreferences_SavedReadAndKeptByProfileSave(t *testing.T) {
	me := timeZoneHandler(t, "ada")
	theme, locale := preferencesOf(t, me)
	require.Nil(t, theme)
	require.Nil(t, locale)

	code, body := me("preferences", `{"theme":"dark","locale":"fr"}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, map[string]any{"theme": "dark", "locale": "fr"}, body)

	code, body = me("preferences", `{"locale":"zh-Hant-TW"}`)
	require.Equal(t, http.StatusOK, code, "10 characters that match the pattern")
	require.Equal(t, map[string]any{"theme": "dark", "locale": "zh-Hant-TW"}, body, "an omitted theme is left as stored")

	code, _ = me("save-profile", `{"name":"Ada","theme":"light","locale":"de"}`)
	require.Equal(t, http.StatusOK, code)
	theme, locale = preferencesOf(t, me)
	require.Equal(t, "dark", theme, "a profile save keeps the theme and cannot write it")
	require.Equal(t, "zh-Hant-TW", locale)
}

func TestMePreferences_BadValueIs400AndWritesNothing(t *testing.T) {
	me := timeZoneHandler(t, "ben")
	for body, field := range map[string]string{
		`{"theme":"blue"}`:                              "theme",
		`{"locale":"zh-Hant-TWX"}`:                      "locale",
		`{"locale":"FR"}`:                               "locale",
		`{"theme":"dark","locale":"x"}`:                 "locale",
		`{"locale":"` + strings.Repeat("a", 500) + `"}`: "locale",
	} {
		code, out := me("preferences", body)
		require.Equal(t, http.StatusBadRequest, code, body)
		require.Equal(t, "invalid_preference", out["code"], body)
		require.Equal(t, field, out["field"], body)
		require.NotEmpty(t, out["allowed"], body)
		require.LessOrEqual(t, len([]rune(out["value"].(string))), 33, "a long value is not echoed whole")
	}
	theme, locale := preferencesOf(t, me)
	require.Nil(t, theme, "a refused theme writes nothing, nor the locale sent beside it")
	require.Nil(t, locale)
}
