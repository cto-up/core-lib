package core

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// recoverLink sends the two values and gives the answer and what Kratos received.
func recoverLink(t *testing.T, flow, token string) (*httptest.ResponseRecorder, []url.Values) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	var got []url.Values
	kratos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.Query())
		http.SetCookie(w, &http.Cookie{Name: "ory_kratos_session", Value: "s"})
		w.Header().Set("Location", "http://ui.test/settings?flow=settings-1")
		w.WriteHeader(http.StatusSeeOther)
	}))
	defer kratos.Close()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/public-api/v1/auth/recovery", nil)
	(&RecoveryHandler{kratosPublicURL: kratos.URL}).HandleRecovery(c, core.HandleRecoveryParams{Flow: flow, Token: token})
	return w, got
}

func TestRecoveryLink(t *testing.T) {
	const flow = "3f1c8a52-3a0f-4a3e-9a51-0f9b1f2d7c11"

	t.Run("a real link signs in", func(t *testing.T) {
		token := strings.Repeat("aB3_-.~", 9) + "x"
		w, got := recoverLink(t, flow, token)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.Contains(t, w.Body.String(), `"settings_flow_id":"settings-1"`)
		require.Equal(t, []url.Values{{"flow": {flow}, "token": {token}}}, got)
	})
	t.Run("a value adds no parameter", func(t *testing.T) {
		_, got := recoverLink(t, "x&a=b", "a&flow=y")
		require.Equal(t, []url.Values{{"flow": {"x&a=b"}, "token": {"a&flow=y"}}}, got)
	})
	t.Run("over 200 characters", func(t *testing.T) {
		long := strings.Repeat("é", 201)
		for field, values := range map[string][2]string{"flow": {long, "t"}, "token": {flow, long}} {
			w, got := recoverLink(t, values[0], values[1])
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, field)
			require.Contains(t, w.Body.String(), `"field":"`+field+`"`)
			require.Contains(t, w.Body.String(), `"size":201`)
			require.Empty(t, got, "Kratos is not asked")
		}
		w, _ := recoverLink(t, flow, strings.Repeat("é", 200))
		require.Equal(t, http.StatusOK, w.Code)
	})
}
