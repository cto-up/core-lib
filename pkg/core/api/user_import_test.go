package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

type importProvider struct{ auth.AuthProvider }

func (importProvider) GetAuthClientForSubdomain(context.Context, string) (auth.AuthClient, error) {
	return nil, nil
}

type importUsers struct {
	access.UserService
	creates atomic.Int32
	err     error
}

func (u *importUsers) CreateUser(context.Context, auth.AuthClient, string, core.NewUser, *string) (repository.CoreUser, error) {
	u.creates.Add(1)
	return repository.CoreUser{}, u.err
}

// importServer serves the import to a signed-in organisation admin.
func importServer(t *testing.T, users *importUsers) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	uh := &UserAdminHandler{userOps{authProvider: importProvider{}, userService: users}}
	r := gin.New()
	r.POST("/import", func(c *gin.Context) {
		c.Request.Host = "acme.ctoup.localhost"
		c.Set(auth.AUTH_TENANT_ID_KEY, "acme")
		c.Set(auth.AUTH_CLAIMS, map[string]interface{}{string(core.CUSTOMERADMIN): true})
		uh.ImportUsersFromAdmin(c)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func importRequest(t *testing.T, srv *httptest.Server, csv string) *http.Request {
	t.Helper()
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	part, _ := mw.CreateFormFile("file", "users.csv")
	_, _ = part.Write([]byte(csv))
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/import", &form)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", "http://acme.ctoup.localhost:5173")
	return req
}

func usersCSV(rows int) string {
	var b strings.Builder
	b.WriteString("\ufefflastname;firstname;email;is_customer_admin;silent\n")
	for i := range rows {
		fmt.Fprintf(&b, "L%d;F%d;u%d@example.com;no;yes\n", i, i, i)
	}
	return b.String()
}

func TestAnImportOverALimitCreatesNobody(t *testing.T) {
	for _, tt := range []struct {
		name, csv, code, message string
		status                   int
	}{
		{"rows", usersCSV(1001), "too_many_items",
			"rows has 1,001 items; the limit is 1,000. Nothing was saved. Split it into several files.", http.StatusUnprocessableEntity},
		{"size, just over", usersCSV(1) + strings.Repeat("x", 1<<20), "request_too_large",
			"The file is 1,048,657 bytes; the limit is 1,048,576 bytes. Nothing was imported. Split it into several files.", http.StatusRequestEntityTooLarge},
		{"size, far over", usersCSV(1) + strings.Repeat("x", 3<<20), "request_too_large",
			"the limit is 1,048,576 bytes. Nothing was imported. Split it into several files.", http.StatusRequestEntityTooLarge},
	} {
		t.Run(tt.name, func(t *testing.T) {
			users := &importUsers{}
			srv := importServer(t, users)
			resp, err := http.DefaultClient.Do(importRequest(t, srv, tt.csv))
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tt.status, resp.StatusCode)
			var body struct{ Code, Message string }
			require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
			require.Equal(t, tt.code, body.Code)
			require.Contains(t, body.Message, tt.message)
			require.Zero(t, users.creates.Load())
		})
	}
}

func TestAnImportTellsItsErrorsOnceAtTheEnd(t *testing.T) {
	users := &importUsers{err: fmt.Errorf("kratos unavailable")}
	resp, err := http.DefaultClient.Do(importRequest(t, importServer(t, users), usersCSV(1000)))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))

	var last string
	withErrors, events := 0, 0
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data:")
		if !ok {
			continue
		}
		events++
		if strings.Contains(data, "kratos unavailable") {
			withErrors++
		}
		last = data
	}
	require.NoError(t, lines.Err())
	require.Equal(t, 1, withErrors)
	require.Equal(t, 1001, events, "one per row, then the end")
	require.Equal(t, 1000, strings.Count(last, "kratos unavailable"))
	require.Contains(t, last, `"progress":100`)
	require.EqualValues(t, 1000, users.creates.Load())
}

func TestAnImportStopsWhenTheCallerLeaves(t *testing.T) {
	users := &importUsers{}
	ctx, leave := context.WithCancel(context.Background())
	resp, err := http.DefaultClient.Do(importRequest(t, importServer(t, users), usersCSV(1000)).WithContext(ctx))
	require.NoError(t, err)
	defer resp.Body.Close()
	_, err = bufio.NewReaderSize(resp.Body, 16).ReadByte()
	require.NoError(t, err)
	leave()

	require.Eventually(t, func() bool {
		stacks := make([]byte, 1<<20)
		return !strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "ImportUsersFromAdmin")
	}, 5*time.Second, 20*time.Millisecond, "the import's goroutine is still there")
	require.Less(t, users.creates.Load(), int32(1000))
}
