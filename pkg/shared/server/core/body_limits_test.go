package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	_ "gocloud.dev/blob/memblob"

	coreapi "github.com/cto-up/core-lib/pkg/core/api"
	"github.com/cto-up/core-lib/pkg/shared/config"
)

// testConfig is the real router on a database and a Kratos that do not answer:
// a body over the limit is refused before either is asked.
func testConfig(t *testing.T, limits BodyLimits) *ServerConfig {
	t.Helper()
	gin.SetMode(gin.TestMode)
	prev := config.Current()
	config.Set(config.Config{
		Site:    config.Site{Domain: "ctoup.localhost"},
		Email:   config.Email{RecipientKey: base64.StdEncoding.EncodeToString(make([]byte, 32))},
		Kratos:  config.Kratos{AdminURL: "http://127.0.0.1:1", PublicURL: "http://127.0.0.1:1"},
		Storage: config.Storage{LocalPath: "mem://"},
	})
	t.Cleanup(func() { config.Set(prev) })
	// The router registers its pool's metrics, once per process.
	registerer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = prometheus.NewRegistry()
	t.Cleanup(func() { prometheus.DefaultRegisterer = registerer })
	pool, err := pgxpool.New(context.Background(), "postgres://nobody:nothing@127.0.0.1:1/none?connect_timeout=1")
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return initializeServerConfig(pool, func(*gin.Context) {}, limits)
}

// send posts size bytes, with their length declared or not.
func send(r http.Handler, path string, size int, declared bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(make([]byte, size)))
	if !declared {
		req.ContentLength = -1
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func requireTooLarge(t *testing.T, w *httptest.ResponseRecorder, limit int64) {
	t.Helper()
	require.Equal(t, http.StatusRequestEntityTooLarge, w.Code, w.Body.String())
	var got struct {
		Code, Message string
		Limit         int64
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	require.Equal(t, "request_too_large", got.Code)
	require.Equal(t, limit, got.Limit)
	require.Contains(t, got.Message, "Nothing was saved. Send less at once.")
}

// readBody answers the number of bytes the handler could read.
func readBody(c *gin.Context) {
	n, err := io.Copy(io.Discard, c.Request.Body)
	if err != nil {
		c.Status(http.StatusTeapot)
		return
	}
	c.JSON(http.StatusOK, n)
}

func TestABodyOverItsRoutesLimitIsRefusedBeforeTheHandler(t *testing.T) {
	sc := testConfig(t, BodyLimits{
		Default: 2 << 20, Public: 64 << 10,
		Routes:  map[string]int64{"POST /api/v1/wide": 3 << 20},
		Uploads: map[string]int64{"POST /api/v1/file": 4 << 20},
	})
	// gin.WrapF is the app's handler here, and a library's without this.
	sc.bodyLimits.appModule = "github.com/gin-gonic"
	app := gin.WrapF(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(w, r.Body) })
	for _, path := range []string{"/api/v1/ordinary", "/public-api/v1/form", "/api/v1/wide"} {
		sc.Router.POST(path, app)
	}
	sc.Router.POST("/api/v1/file", readBody)
	require.NoError(t, sc.CheckBodyLimits())

	for _, tt := range []struct {
		name, path string
		limit      int64
	}{
		{"core, public", "/public-api/v1/sign-up", 1 << 20},
		{"core, signed in", "/api/v1/me/time-zone/detected", 1 << 20},
		{"no such route", "/api/v1/nothing", 1 << 20},
		{"the app's own", "/api/v1/ordinary", 2 << 20},
		{"the app's own, public", "/public-api/v1/form", 64 << 10},
		{"the app's own, wider", "/api/v1/wide", 3 << 20},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requireTooLarge(t, send(sc.Router, tt.path, int(tt.limit)+1, true), tt.limit)
			requireTooLarge(t, send(sc.Router, tt.path, int(tt.limit)+1, false), tt.limit)
			for _, declared := range []bool{true, false} {
				require.NotEqual(t, http.StatusRequestEntityTooLarge, send(sc.Router, tt.path, int(tt.limit), declared).Code)
			}
		})
	}

	t.Run("core's own uploads exist and answer for themselves", func(t *testing.T) {
		for route := range coreapi.UploadRoutes() {
			path := strings.TrimPrefix(route, "POST ")
			require.NotContains(t, []int{http.StatusNotFound, http.StatusRequestEntityTooLarge}, send(sc.Router, path, 2<<20, true).Code, route)
		}
	})

	t.Run("a form header changes nothing", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/public-api/v1/sign-up", strings.NewReader(strings.Repeat("a", 2<<20)))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=x")
		w := httptest.NewRecorder()
		sc.Router.ServeHTTP(w, req)
		requireTooLarge(t, w, 1<<20)
	})

	t.Run("an upload takes a file at its limit, in its form", func(t *testing.T) {
		for _, declared := range []bool{true, false} {
			w := send(sc.Router, "/api/v1/file", 4<<20+1000, declared)
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, "4195304", w.Body.String())
		}
		requireTooLarge(t, send(sc.Router, "/api/v1/file", 5<<20, true), 4<<20)
		require.Equal(t, http.StatusTeapot, send(sc.Router, "/api/v1/file", 5<<20, false).Code, "cut while the handler reads it")
	})
}

func TestARouteKeepsItsOwnStricterLimit(t *testing.T) {
	l, err := newBodyLimiter(BodyLimits{Default: 1 << 20})
	require.NoError(t, err)
	r := gin.New()
	r.Use(l.handle)
	r.POST("/own", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1000)
		readBody(c)
	})
	for _, declared := range []bool{true, false} {
		require.Equal(t, http.StatusTeapot, send(r, "/own", 1001, declared).Code)
		require.Equal(t, http.StatusOK, send(r, "/own", 1000, declared).Code)
	}
}

// An upload's handler starts before the sender is done.
func TestAnUploadIsStreamed(t *testing.T) {
	l, err := newBodyLimiter(BodyLimits{Default: 1 << 20, Uploads: map[string]int64{"POST /stream": 1 << 20}})
	require.NoError(t, err)
	r := gin.New()
	r.Use(l.handle)
	first := make(chan byte)
	r.POST("/stream", func(c *gin.Context) {
		b := make([]byte, 1)
		_, _ = c.Request.Body.Read(b)
		first <- b[0]
	})
	srv := httptest.NewServer(r)
	defer srv.Close()
	body, sender := io.Pipe()
	go func() {
		resp, err := http.Post(srv.URL+"/stream", "application/octet-stream", body)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	_, err = sender.Write([]byte("x"))
	require.NoError(t, err)
	require.Equal(t, byte('x'), <-first)
	_ = sender.Close()
}

func TestAnUnknownListedRouteFailsTheStart(t *testing.T) {
	sc := testConfig(t, BodyLimits{
		Default: 1 << 20,
		Routes:  map[string]int64{"PUT /api/v1/me/profile": 2 << 20, "POST /api/v1/lesons/:id": 2 << 20},
		Uploads: map[string]int64{"GET /api/v1/files": 5 << 20},
	})
	require.EqualError(t, sc.CheckBodyLimits(),
		"BodyLimits names routes that do not exist: GET /api/v1/files, POST /api/v1/lesons/:id")
}

func TestLimitsNeedADefault(t *testing.T) {
	_, err := newBodyLimiter(BodyLimits{Public: 1})
	require.Error(t, err)
}

func TestLimitOfARouteByTheModuleOfItsHandler(t *testing.T) {
	l, err := newBodyLimiter(BodyLimits{Default: 2, Public: 3})
	require.NoError(t, err)
	require.Equal(t, coreModule, l.appModule, "read from the running binary")
	l.appModule = "ctoup.com/hubapp"
	for _, tt := range []struct {
		path, handler string
		want          int64
	}{
		{"/public-api/v1/sign-up", "github.com/cto-up/core-lib/api/openapi/core.(*ServerInterfaceWrapper).Signup-fm", coreBodyLimit},
		{"/api/v1/agents", "github.com/cto-up/agent-lib/api/openapi/agent.(*ServerInterfaceWrapper).CreateAgent-fm", libraryBodyLimit},
		{"/mcp/v1/agent", "github.com/gin-gonic/gin.WrapH.func1", libraryBodyLimit},
		{"/public-api/v1/hooks/:id", "github.com/cto-up/workflow-lib/pkg/api.(*H).Hook-fm", 3},
		{"/api/v1/things", "ctoup.com/hubapp/api/openapi/hub.(*ServerInterfaceWrapper).CreateThing-fm", 2},
		{"/api/v1/inline", "main.main.func1", 2},
	} {
		require.Equal(t, tt.want, l.limitOf(http.MethodPost, tt.path, tt.handler), tt.path)
	}
	l, err = newBodyLimiter(BodyLimits{Default: 2})
	require.NoError(t, err)
	require.EqualValues(t, 2, l.limitOf(http.MethodPost, "/public-api/v1/form", "main.f"), "no Public means Default")
}

func TestAnOptionalRouteBringsItsOwnLimit(t *testing.T) {
	listed := map[string]int64{}
	sc := testConfig(t, BodyLimits{Default: 1 << 10, Routes: listed})
	sc.bodyLimits.appModule = "github.com/cto-up/core-lib"
	sc.Router.POST("/public-api/v1/hook", readBody)
	sc.Router.POST("/api/v1/sound", readBody)
	sc.LimitBody("POST /public-api/v1/hook", 2<<20)
	sc.LimitUpload("POST /api/v1/sound", 3<<20)
	require.NoError(t, sc.CheckBodyLimits())

	require.Equal(t, http.StatusOK, send(sc.Router, "/public-api/v1/hook", 2<<20, true).Code)
	requireTooLarge(t, send(sc.Router, "/public-api/v1/hook", 2<<20+1, true), 2<<20)
	require.Equal(t, http.StatusOK, send(sc.Router, "/api/v1/sound", 3<<20, false).Code)
	requireTooLarge(t, send(sc.Router, "/api/v1/sound", 3<<20+uploadEnvelope+1, true), 3<<20)
	require.Empty(t, listed, "the app's own list is not changed")

	sc.LimitBody("POST /api/v1/nowhere", 1)
	require.ErrorContains(t, sc.CheckBodyLimits(), "POST /api/v1/nowhere")
}
