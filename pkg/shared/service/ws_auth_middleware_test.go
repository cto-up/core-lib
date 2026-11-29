package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// The WebSocket path promotes ?token= into X-Session-Token before the
// credential is extracted, so whatever a client puts in that parameter is read
// as a native session token. These pin the three rules that decide what gets
// promoted -- the cookie has to keep winning, or a browser upgrade would start
// authenticating with whatever happened to be in the URL.

func wsContext(t *testing.T, target string, headers map[string]string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, target, nil)
	for k, v := range headers {
		c.Request.Header.Set(k, v)
	}
	return c
}

func TestQueryTokenIsPromotedWhenThereIsNoCookie(t *testing.T) {
	c := wsContext(t, "/care_ws?token=native-tok&subdomain=acme", nil)

	promoteQueryToken(c)

	if got := c.GetHeader("X-Session-Token"); got != "native-tok" {
		t.Errorf("X-Session-Token = %q, want the query token promoted", got)
	}
}

// A browser on a same-origin upgrade sends its cookie automatically. If the
// query parameter won, the URL would decide who you are.
func TestCookieBeatsTheQueryToken(t *testing.T) {
	c := wsContext(t, "/care_ws?token=native-tok", map[string]string{
		"Cookie": "ory_kratos_session=cookie-val",
	})

	promoteQueryToken(c)

	if got := c.GetHeader("X-Session-Token"); got != "" {
		t.Errorf("the query token must not be promoted over a cookie, got %q", got)
	}
}

func TestAnExistingHeaderIsNeverOverwritten(t *testing.T) {
	c := wsContext(t, "/care_ws?token=from-url", map[string]string{
		"X-Session-Token": "from-header",
	})

	promoteQueryToken(c)

	if got := c.GetHeader("X-Session-Token"); got != "from-header" {
		t.Errorf("X-Session-Token = %q, want the original header untouched", got)
	}
}

func TestNoQueryTokenLeavesTheRequestAlone(t *testing.T) {
	c := wsContext(t, "/care_ws?subdomain=acme", nil)

	promoteQueryToken(c)

	if got := c.GetHeader("X-Session-Token"); got != "" {
		t.Errorf("X-Session-Token = %q, want nothing invented", got)
	}
}

// office#59: the mobile app opens Office's WebSockets (chat, presence, page
// collaboration) on /api routes, and a WebView cannot set a header on an
// upgrade. The token rides in ?token= on the upgrade only, and is removed from
// the URL once read, so the request log never records it.
func TestTheQueryTokenIsRemovedFromTheURLOnceRead(t *testing.T) {
	c := wsContext(t, "/api/v1/office/chat/stream?conversation=c1&token=native-tok", nil)

	promoteQueryToken(c)

	if got := c.GetHeader("X-Session-Token"); got != "native-tok" {
		t.Fatalf("X-Session-Token = %q, want the query token promoted", got)
	}
	if got := c.Request.URL.String(); got != "/api/v1/office/chat/stream?conversation=c1" {
		t.Errorf("URL = %q, want the token gone and the other parameters kept", got)
	}
}

func TestOnlyAWebSocketUpgradeTakesTheQueryToken(t *testing.T) {
	upgrade := wsContext(t, "/api/v1/x?token=t1", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"})
	plain := wsContext(t, "/api/v1/x?token=t1", nil)

	promoteUpgradeQueryToken(upgrade)
	promoteUpgradeQueryToken(plain)

	if got := upgrade.GetHeader("X-Session-Token"); got != "t1" {
		t.Errorf("upgrade: X-Session-Token = %q, want t1", got)
	}
	if got := plain.GetHeader("X-Session-Token"); got != "" {
		t.Errorf("plain GET: X-Session-Token = %q, want no promotion (a link must not carry a session)", got)
	}
}
