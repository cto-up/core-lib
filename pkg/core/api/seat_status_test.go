package core

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
)

func TestARefusedSeatAnswers402AndAnythingElse500(t *testing.T) {
	refused := fmt.Errorf("%w: plan limit reached", sharedservice.ErrSeatRefused)
	if got := addMemberStatus(refused); got != http.StatusPaymentRequired {
		t.Fatalf("seat refused = %d, want 402", got)
	}
	if got := membershipErrorStatus(refused); got != http.StatusPaymentRequired {
		t.Fatalf("membership seat refused = %d, want 402", got)
	}
	if got := addMemberStatus(errors.New("db down")); got != http.StatusInternalServerError {
		t.Fatalf("other error = %d, want 500", got)
	}
}
