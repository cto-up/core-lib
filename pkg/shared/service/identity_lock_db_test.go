//go:build testutils

package service

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/testutils"
)

func TestIdentityLockAcrossServers(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := t.Context()
	// Two locks on one database stand for two servers.
	one, err := NewPostgresIdentityLock(ctx, store.ConnPool)
	require.NoError(t, err)
	defer one.Close()
	two, err := NewPostgresIdentityLock(ctx, store.ConnPool)
	require.NoError(t, err)
	defer two.Close()

	t.Run("one change at a time for a person", func(t *testing.T) {
		var inside, most atomic.Int32
		var wg sync.WaitGroup
		for i := range 20 {
			lock := []*PostgresIdentityLock{one, two}[i%2]
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := lock.WithIdentity(ctx, "ann", func(context.Context) error {
					if n := inside.Add(1); n > most.Load() {
						most.Store(n)
					}
					time.Sleep(2 * time.Millisecond)
					inside.Add(-1)
					return nil
				}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		require.EqualValues(t, 1, most.Load())
	})

	t.Run("50 changes to 50 people while the pool is empty", func(t *testing.T) {
		for range store.ConnPool.Config().MaxConns {
			held, err := store.ConnPool.Acquire(ctx)
			require.NoError(t, err)
			defer held.Release()
		}
		var done atomic.Int32
		var wg sync.WaitGroup
		for i := range 50 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := one.WithIdentity(ctx, fmt.Sprint("person-", i), func(context.Context) error {
					time.Sleep(5 * time.Millisecond)
					done.Add(1)
					return nil
				}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		require.EqualValues(t, 50, done.Load())
	})

	t.Run("a refusal of the provider reaches the caller", func(t *testing.T) {
		refused := fmt.Errorf("refused")
		err := one.WithIdentity(ctx, "ann", func(context.Context) error { return refused })
		require.Equal(t, refused, err)
	})
}
