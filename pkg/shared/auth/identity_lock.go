package auth

import (
	"context"
	"sync"
)

// IdentityLock lets one change at a time through for a sign-in account: an
// account is read, changed and written back whole, so two at once undo each
// other (office#1434). fn must not use the app's database pool: callers may be
// holding its last connections while they wait here.
type IdentityLock interface {
	WithIdentity(ctx context.Context, uid string, fn func(context.Context) error) error
}

var (
	identityLockMu sync.RWMutex
	identityLock   IdentityLock = NewLocalIdentityLock()
)

// SetIdentityLock installs the lock shared by the servers of a product. Until
// then the lock holds within this process only.
func SetIdentityLock(l IdentityLock) {
	identityLockMu.Lock()
	defer identityLockMu.Unlock()
	if l == nil {
		l = NewLocalIdentityLock()
	}
	identityLock = l
}

// WithIdentityLock runs fn while nothing else changes the account uid.
func WithIdentityLock(ctx context.Context, uid string, fn func(context.Context) error) error {
	identityLockMu.RLock()
	l := identityLock
	identityLockMu.RUnlock()
	return l.WithIdentity(ctx, uid, fn)
}

type localTurn struct {
	taken   chan struct{}
	waiting int
}

// LocalIdentityLock serialises changes within one process.
type LocalIdentityLock struct {
	mu    sync.Mutex
	turns map[string]*localTurn
}

func NewLocalIdentityLock() *LocalIdentityLock {
	return &LocalIdentityLock{turns: map[string]*localTurn{}}
}

func (l *LocalIdentityLock) WithIdentity(ctx context.Context, uid string, fn func(context.Context) error) error {
	l.mu.Lock()
	turn, ok := l.turns[uid]
	if !ok {
		turn = &localTurn{taken: make(chan struct{}, 1)}
		l.turns[uid] = turn
	}
	turn.waiting++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if turn.waiting--; turn.waiting == 0 {
			delete(l.turns, uid)
		}
	}()

	select {
	case turn.taken <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-turn.taken }()
	return fn(ctx)
}
