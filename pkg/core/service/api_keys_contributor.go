package service

import (
	"context"
	"fmt"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	sharedservice "github.com/cto-up/core-lib/pkg/shared/service"
)

const apiKeysImpact = "core.apiKeys"

// APIKeysContributor warns that a leaving member's API keys stop working: an
// integration may depend on one.
type APIKeysContributor struct {
	store *db.Store
}

func NewAPIKeysContributor(store *db.Store) sharedservice.UserDataContributor {
	return &APIKeysContributor{store: store}
}

func (c *APIKeysContributor) Name() string { return "api_keys" }

func (c *APIKeysContributor) LeaveImpacts(ctx context.Context, userID, tenantID string) ([]core.LeaveImpact, error) {
	n, err := c.store.CountLiveAPITokensOfUser(ctx, repository.CountLiveAPITokensOfUserParams{UserID: userID, TenantID: tenantID})
	if err != nil {
		return nil, fmt.Errorf("apiKeys.LeaveImpacts: %w", err)
	}
	if n == 0 {
		return []core.LeaveImpact{}, nil
	}
	module, label, count := "core", fmt.Sprintf("%d API key(s) stop working", n), int(n)
	return []core.LeaveImpact{{Module: &module, Key: apiKeysImpact, Label: &label, Count: &count, Severity: core.Info}}, nil
}

func (c *APIKeysContributor) ApplyLeaveDecisions(context.Context, string, string, []core.LeaveDecision) error {
	return nil
}

// Export is empty: the activity log already exports the keys' creation.
func (c *APIKeysContributor) Export(context.Context, string) (any, error) {
	return []any{}, nil
}

// Erase keeps the keys: without its creator's membership a key opens nothing.
func (c *APIKeysContributor) Erase(context.Context, string, string, sharedservice.EraseScope) error {
	return nil
}
