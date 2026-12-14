package helpers

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestAbortIfRefused(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	err := fmt.Errorf("create: %w", inputlimit.Text("name", strings.Repeat("a", 101), 100))
	assert.True(t, AbortIfRefused(c, err))
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.JSONEq(t, `{"code":"text_too_long","field":"name","size":101,"limit":100,
		"message":"name is 101 characters; the limit is 100. Nothing was saved. Shorten it and send it again."}`, w.Body.String())

	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	assert.False(t, AbortIfRefused(c, errors.New("other")))
	assert.False(t, AbortIfRefused(c, nil))
}

func TestAbortIfBodyTooLarge(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	_, err := io.ReadAll(http.MaxBytesReader(w, io.NopCloser(strings.NewReader(strings.Repeat("a", 70_000))), 64<<10))
	assert.True(t, AbortIfBodyTooLarge(c, err))
	assert.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	assert.JSONEq(t, `{"code":"request_too_large","limit":65536,
		"message":"This request is larger than 64 KiB. Nothing was saved. Send less at once."}`, w.Body.String())
}
