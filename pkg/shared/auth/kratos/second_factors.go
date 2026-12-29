package kratos

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	ory "github.com/ory/kratos-client-go"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

var secondFactors = []string{"totp", "webauthn", "lookup_secret"}

// identitiesPerCall is under the 500 ids Kratos takes in one listing.
const identitiesPerCall = 250

// WithoutSecondFactor returns those of uids who can sign in and have no second
// factor. An id Kratos does not hold cannot sign in, so it is left out.
func (k *KratosAuthProvider) WithoutSecondFactor(ctx context.Context, uids []string) ([]string, error) {
	// One id that is not a UUID makes Kratos refuse the whole batch.
	ids := make([]string, 0, len(uids))
	for _, uid := range uids {
		if _, err := uuid.Parse(uid); err == nil {
			ids = append(ids, uid)
		}
	}
	var without []string
	for len(ids) > 0 {
		batch := ids[:min(len(ids), identitiesPerCall)]
		ids = ids[len(batch):]
		identities, _, err := k.adminClient.IdentityAPI.ListIdentities(ctx).
			Ids(batch).
			PageSize(int64(len(batch))).
			IncludeCredential(secondFactors).
			Execute()
		if err != nil {
			return nil, auth.ConvertKratosError(err)
		}
		for _, identity := range identities {
			if identity.Credentials == nil || !hasAnyMFAConfigured(*identity.Credentials) {
				without = append(without, identity.Id)
			}
		}
	}
	return without, nil
}

// ResetSecondFactors removes every second factor of uid, recovery codes
// included, and signs them out everywhere: a lost phone may be a stolen one.
func (k *KratosAuthProvider) ResetSecondFactors(ctx context.Context, uid string) error {
	identity, _, err := k.adminClient.IdentityAPI.GetIdentity(ctx, uid).IncludeCredential(secondFactors).Execute()
	if err != nil {
		return auth.ConvertKratosError(err)
	}
	held := map[string]ory.IdentityCredentials{}
	if identity.Credentials != nil {
		held = *identity.Credentials
	}
	for _, factor := range secondFactors {
		if _, has := held[factor]; !has || (factor == "webauthn" && !hasSecurityKey(held)) {
			continue
		}
		resp, err := k.adminClient.IdentityAPI.DeleteIdentityCredentials(ctx, uid, factor).Execute()
		if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
			return auth.ConvertKratosError(err)
		}
	}
	return k.GetAuthClient().RevokeSessions(ctx, uid)
}
