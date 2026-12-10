package core

import (
	"errors"
	"net/http"

	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
)

// addMemberStatus answers a failed membership: 402 when the seat guard refused
// it (the tenant has no seat left), 500 otherwise.
func addMemberStatus(err error) int {
	if errors.Is(err, sharedservice.ErrSeatRefused) {
		return http.StatusPaymentRequired
	}
	return http.StatusInternalServerError
}
