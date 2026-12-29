package kratos

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

const annID = "3c66043e-4d4e-4009-b73f-2d4d483746af"

// oneIdentity answers as Kratos does: a PUT replaces the account, and what it
// does not send is erased. A read waits a moment for a second one, so that two
// changes without a lock both start from the same copy.
type oneIdentity struct {
	mu      sync.Mutex
	held    map[string]any
	readers chan struct{}
}

func newOneIdentity(tenants ...string) *oneIdentity {
	memberships := []any{}
	for _, tenant := range tenants {
		memberships = append(memberships, map[string]any{"tenant_id": tenant, "roles": []any{"USER"}})
	}
	return &oneIdentity{
		readers: make(chan struct{}, 2),
		held: map[string]any{
			"id": annID, "schema_id": "default", "schema_url": "http://kratos.test/schemas/default", "state": "active",
			"traits":          map[string]any{"email": "ann@alpha.com", "name": "Ann"},
			"metadata_public": map[string]any{"tenant_memberships": memberships, "global_roles": []any{"ADMIN"}},
			"metadata_admin":  map[string]any{"note": "kept"},
		},
	}
}

func (o *oneIdentity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	o.mu.Lock()
	if r.Method == http.MethodPut {
		var sent map[string]any
		_ = json.NewDecoder(r.Body).Decode(&sent)
		for _, field := range []string{"traits", "metadata_public", "metadata_admin"} {
			o.held[field] = sent[field]
		}
	}
	answer, _ := json.Marshal(o.held)
	o.mu.Unlock()

	if r.Method == http.MethodGet {
		o.readers <- struct{}{}
		for deadline := time.Now().Add(150 * time.Millisecond); len(o.readers) < 2 && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		defer func() { <-o.readers }()
	}
	_, _ = w.Write(answer)
}

func (o *oneIdentity) tenants() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	metadata, _ := o.held["metadata_public"].(map[string]any)
	memberships, _ := metadata["tenant_memberships"].([]any)
	var out []string
	for _, m := range memberships {
		held := m.(map[string]any)
		roles, _ := json.Marshal(held["roles"])
		out = append(out, held["tenant_id"].(string)+string(roles))
	}
	return strings.Join(out, " ")
}

func atOnce(t *testing.T, changes ...func() error) {
	t.Helper()
	var wg sync.WaitGroup
	for _, change := range changes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := change(); err != nil {
				t.Errorf("change: %v", err)
			}
		}()
	}
	wg.Wait()
}

func membership(tenantID, role string) map[string]any {
	return map[string]any{"tenant_memberships": map[string]any{"tenant_id": tenantID, "roles": []string{role}}}
}

func TestTwoMembershipChangesAtOnce(t *testing.T) {
	kratos := newOneIdentity("alpha")
	client := newTestClient(t, kratos)
	atOnce(t,
		func() error { return client.RemoveTenantMembershipClaim(context.Background(), annID, "alpha") },
		func() error {
			return client.SetCustomUserClaims(context.Background(), annID, membership("beta", "USER"))
		},
	)
	if got := kratos.tenants(); got != `beta["USER"]` {
		t.Fatalf("memberships = %s; want beta only", got)
	}
}

func TestTwoRoleChangesAtOnce(t *testing.T) {
	kratos := newOneIdentity("alpha", "beta")
	client := newTestClient(t, kratos)
	atOnce(t,
		func() error {
			return client.SetCustomUserClaims(context.Background(), annID, membership("alpha", "CUSTOMER_ADMIN"))
		},
		func() error {
			return client.SetCustomUserClaims(context.Background(), annID, membership("beta", "ADMIN"))
		},
	)
	got := kratos.tenants()
	if !strings.Contains(got, `alpha["CUSTOMER_ADMIN"]`) || !strings.Contains(got, `beta["ADMIN"]`) {
		t.Fatalf("memberships = %s; want both new roles", got)
	}
}

func TestAnEmailChangesBesideANewMembership(t *testing.T) {
	kratos := newOneIdentity("alpha")
	client := newTestClient(t, kratos)
	atOnce(t,
		func() error {
			_, err := client.UpdateUser(context.Background(), annID, (&auth.UserToUpdate{}).Email("Ann.B@alpha.com"))
			return err
		},
		func() error {
			return client.SetCustomUserClaims(context.Background(), annID, membership("beta", "USER"))
		},
	)
	if got := kratos.tenants(); got != `alpha["USER"] beta["USER"]` {
		t.Errorf("memberships = %s; want alpha and beta", got)
	}
	if got := kratos.held["traits"].(map[string]any)["email"]; got != "ann.b@alpha.com" {
		t.Errorf("email = %v", got)
	}
}

// Kratos erases the metadata a PUT does not send: a confirmed email used to
// take every membership and role away.
func TestUpdateUserKeepsWhatItDoesNotChange(t *testing.T) {
	kratos := newOneIdentity("alpha")
	client := newTestClient(t, kratos)
	if _, err := client.UpdateUser(context.Background(), annID, (&auth.UserToUpdate{}).EmailVerified(true)); err != nil {
		t.Fatal(err)
	}
	if got := kratos.tenants(); got != `alpha["USER"]` {
		t.Errorf("memberships = %s; want alpha", got)
	}
	if err := client.SetCustomUserClaims(context.Background(), annID, membership("beta", "USER")); err != nil {
		t.Fatal(err)
	}
	if got, _ := kratos.held["metadata_admin"].(map[string]any); got["note"] != "kept" {
		t.Errorf("metadata_admin = %v; want it kept", got)
	}
}

func TestEveryIdentityWriteTakesTheLock(t *testing.T) {
	allowed := map[string]int{"change_identity.go": 1, "provider.go": 1} // provider.go: setEmailVerified, under WithIdentityLock
	write := regexp.MustCompile(`\.(UpdateIdentity|PatchIdentity)\(`)
	found := map[string]int{}
	err := filepath.WalkDir("../../../..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		raw, err := os.ReadFile(path)
		if n := len(write.FindAll(raw, -1)); n > 0 {
			found[filepath.Base(path)] += n
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for file, n := range found {
		if allowed[file] != n {
			t.Errorf("%s writes an identity %d times, want %d: go through changeIdentity", file, n, allowed[file])
		}
	}
}
