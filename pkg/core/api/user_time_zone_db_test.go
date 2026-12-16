//go:build testutils

package core

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

type meCall func(route, body string) (int, map[string]any)

func meAs(t *testing.T, uh *UserHandler, userID string) meCall {
	return func(route, body string) (int, map[string]any) {
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(auth.AUTH_TENANT_ID_KEY, "acme")
		c.Set(auth.AUTH_USER_ID, userID)
		switch route {
		case "detect":
			uh.DetectMeTimeZone(c)
		case "set":
			uh.UpdateMeTimeZone(c)
		case "preferences":
			uh.UpdateMePreferences(c)
		case "save-profile":
			uh.UpdateMeProfile(c)
		case "profile":
			uh.GetMeProfile(c)
		}
		c.Writer.WriteHeaderNow()
		var out map[string]any
		if w.Body.Len() > 0 {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
		}
		return w.Code, out
	}
}

func timeZoneHandler(t *testing.T, userID string) meCall {
	store := testutils.NewTestStore(t)
	_, err := store.CreateSharedUser(context.Background(), repository.CreateSharedUserParams{ID: userID})
	require.NoError(t, err)
	uh := &UserHandler{store: store, userService: access.NewSharedUserService(store, nil)}
	return meAs(t, uh, userID)
}

// office#304, the ticket's scenarios end to end through the handlers.
func TestMeTimeZone_DetectedWhileAutomaticPickedKeptByProfileSave(t *testing.T) {
	me := timeZoneHandler(t, "ada")
	zoneOf := func() (any, any) {
		code, profile := me("profile", "")
		require.Equal(t, http.StatusOK, code)
		return profile["timeZone"], profile["timeZoneAutomatic"]
	}

	code, _ := me("detect", `{"timeZone":"Europe/Paris"}`)
	require.Equal(t, http.StatusNoContent, code)
	zone, automatic := zoneOf()
	require.Equal(t, "Europe/Paris", zone)
	require.Equal(t, true, automatic)

	code, _ = me("detect", `{"timeZone":"America/New_York"}`)
	require.Equal(t, http.StatusNoContent, code)
	zone, _ = zoneOf()
	require.Equal(t, "America/New_York", zone)

	code, body := me("set", `{"timeZone":"Asia/Tokyo","automatic":false}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, map[string]any{"timeZone": "Asia/Tokyo", "automatic": false}, body)

	code, _ = me("detect", `{"timeZone":"Europe/Paris"}`)
	require.Equal(t, http.StatusNoContent, code)
	zone, automatic = zoneOf()
	require.Equal(t, "Asia/Tokyo", zone, "a picked zone is not replaced by a detected one")
	require.Equal(t, false, automatic)

	code, _ = me("save-profile", `{"name":"Ada","phoneNumber":"+33","timeZone":"Europe/Berlin","timeZoneAutomatic":true}`)
	require.Equal(t, http.StatusOK, code)
	zone, automatic = zoneOf()
	require.Equal(t, "Asia/Tokyo", zone, "a profile save keeps the zone and cannot write it")
	require.Equal(t, false, automatic)

	code, body = me("set", `{"automatic":true}`)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, map[string]any{"timeZone": "Asia/Tokyo", "automatic": true}, body)

	code, _ = me("detect", `{"timeZone":"Europe/Paris"}`)
	require.Equal(t, http.StatusNoContent, code)
	zone, _ = zoneOf()
	require.Equal(t, "Europe/Paris", zone, "picking Automatic resumes detection")
}

func TestMeTimeZone_InvalidZoneIs400AndWritesNothing(t *testing.T) {
	me := timeZoneHandler(t, "ben")

	code, _ := me("detect", `{"timeZone":"Mars/Olympus"}`)
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = me("set", `{"timeZone":"Mars/Olympus","automatic":false}`)
	require.Equal(t, http.StatusBadRequest, code)
	code, _ = me("set", `{"automatic":false}`)
	require.Equal(t, http.StatusBadRequest, code)

	_, profile := me("profile", "")
	require.NotContains(t, profile, "timeZone")
	require.NotContains(t, profile, "timeZoneAutomatic")
}
