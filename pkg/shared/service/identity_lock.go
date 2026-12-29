package service

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
)

const (
	identityLockConnections = 4
	// The wait and the change together: a stuck provider must not hold every
	// later change to the account.
	identityLockTimeout = 20 * time.Second
)

// PostgresIdentityLock holds the lock across the servers that share a database.
// It has its own few connections: a caller often holds one of the app's pool
// already, and asking that pool for a second one can block everybody.
type PostgresIdentityLock struct {
	local *auth.LocalIdentityLock
	pool  *pgxpool.Pool
}

func NewPostgresIdentityLock(ctx context.Context, app *pgxpool.Pool) (*PostgresIdentityLock, error) {
	config := app.Config()
	config.MaxConns = identityLockConnections
	config.MinConns = 0
	config.MinIdleConns = 0
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("identity lock: %w", err)
	}
	return &PostgresIdentityLock{local: auth.NewLocalIdentityLock(), pool: pool}, nil
}

func (l *PostgresIdentityLock) Close() { l.pool.Close() }

func (l *PostgresIdentityLock) WithIdentity(ctx context.Context, uid string, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, identityLockTimeout)
	defer cancel()
	// The turn within this process first, so that a crowd on one account waits
	// with a single connection.
	return l.local.WithIdentity(ctx, uid, func(ctx context.Context) error {
		var changed error
		err := pgx.BeginFunc(ctx, l.pool, func(tx pgx.Tx) error {
			if err := repository.New(tx).LockIdentity(ctx, uid); err != nil {
				return fmt.Errorf("identity lock: %w", err)
			}
			changed = fn(ctx)
			return nil
		})
		// The provider has the last word: losing the lock's own connection after
		// the write does not undo it.
		if changed != nil {
			return changed
		}
		return err
	})
}
