package core

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	core "github.com/cto-up/core-lib/api/openapi/core"
	access "github.com/cto-up/core-lib/pkg/shared/service"
)

// A removed member stays in the list as inactive, and the lookup counts only
// active ones — opening that row must say "not found", not "server error".
type noActiveMembership struct{ access.UserService }

func (noActiveMembership) GetUserByTenantIDByID(*gin.Context, string, string) (core.User, error) {
	return core.User{}, pgx.ErrNoRows
}

func TestOpeningARemovedMemberIsNotFound(t *testing.T) {
	c, rec := privilegedContext(t, ``)
	o := &userOps{userService: noActiveMembership{}}

	o.getUserByID(c, func(*gin.Context) (scoped, error) { return scoped{id: "tenant-1"}, nil }, "removed-user")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}
