package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// office#786: a member could replace the organisation's profile.
func TestProfileAndTranslationWritesNeedAnAdmin(t *testing.T) {
	gin.SetMode(gin.TestMode)
	id := uuid.New()
	// Nil stores: a refused call must answer before it reaches the database.
	writes := map[string]func(c *gin.Context){
		"UpdateTenantProfile": (&TenantHandler{}).UpdateTenantProfile,
		"CreateTranslation":   (&TranslationHandler{}).CreateTranslation,
		"UpdateTranslation":   func(c *gin.Context) { (&TranslationHandler{}).UpdateTranslation(c, id) },
		"DeleteTranslation":   func(c *gin.Context) { (&TranslationHandler{}).DeleteTranslation(c, id) },
	}
	// No tenant is set, so a caller who is let in stops at the 500 that says so.
	want := map[string]int{
		"USER":            http.StatusForbidden,
		"ADMIN":           http.StatusInternalServerError,
		"CUSTOMER_ADMIN":  http.StatusInternalServerError,
		"SUPER_ADMIN":     http.StatusInternalServerError,
		"ACTING_RESELLER": http.StatusInternalServerError,
	}
	for name, call := range writes {
		for role, code := range want {
			t.Run(name+"/"+role, func(t *testing.T) {
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPut, "/", strings.NewReader(`{}`))
				c.Set(auth.AUTH_CLAIMS, map[string]interface{}{role: true})
				call(c)
				if w.Code != code {
					t.Fatalf("status = %d, want %d (%s)", w.Code, code, w.Body.String())
				}
			})
		}
	}
}
