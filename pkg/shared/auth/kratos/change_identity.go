package kratos

import (
	"context"
	"errors"

	ory "github.com/ory/kratos-client-go"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

// errUnchanged ends a change that has nothing to write.
var errUnchanged = errors.New("identity unchanged")

// changeIdentity is the only way an account is written: read, changed and
// written back under its lock (office#1434). Kratos replaces the whole account
// and erases the metadata it is not sent, so body starts with everything held.
func (k *KratosAuthClient) changeIdentity(ctx context.Context, uid string, change func(*ory.Identity, *ory.UpdateIdentityBody) error) (*ory.Identity, error) {
	var changed *ory.Identity
	err := auth.WithIdentityLock(ctx, uid, func(ctx context.Context) error {
		existing, _, err := k.adminClient.IdentityAPI.GetIdentity(ctx, uid).Execute()
		if err != nil {
			return auth.ConvertKratosError(err)
		}
		traits, ok := existing.Traits.(map[string]interface{})
		if !ok {
			traits = map[string]interface{}{}
		}
		state := ""
		if existing.State != nil {
			state = *existing.State
		}
		body := ory.NewUpdateIdentityBody(existing.SchemaId, state, traits)
		body.MetadataPublic = existing.MetadataPublic
		body.MetadataAdmin = existing.MetadataAdmin

		if err := change(existing, body); err != nil {
			if errors.Is(err, errUnchanged) {
				changed = existing
				return nil
			}
			return err
		}
		changed, _, err = k.adminClient.IdentityAPI.UpdateIdentity(ctx, uid).UpdateIdentityBody(*body).Execute()
		return auth.ConvertKratosError(err)
	})
	return changed, err
}

func publicMetadata(existing *ory.Identity) map[string]interface{} {
	if held, ok := existing.MetadataPublic.(map[string]interface{}); ok {
		return held
	}
	return map[string]interface{}{}
}
