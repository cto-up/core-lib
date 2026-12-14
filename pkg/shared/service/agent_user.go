package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/activity"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
)

const (
	// MaxAgentUserName is the longest name of an agent user, in characters.
	MaxAgentUserName = 100
	// MaxAgentUsers is the most agent users an organization has at a time.
	MaxAgentUsers = 50

	agentUserKind = "agent"
)

var (
	// ErrAgentUser refuses a change made for people: an agent user keeps the
	// role USER, in the one organization that created it (office#520).
	ErrAgentUser = errors.New("this member is an AI agent: it keeps the role USER, in this organization only. To remove it, delete it from the agent users")

	ErrAgentUserNotFound = errors.New("no such agent user in this organization")
	ErrAgentUserUnnamed  = errors.New("name is required")
)

// AgentUserLimitError is a name, or a number of agent users, over its limit.
type AgentUserLimitError struct {
	Field       string
	Size, Limit int
}

func (e AgentUserLimitError) Error() string {
	if e.Field == "name" {
		return fmt.Sprintf("name is %d characters; the limit is %d. Nothing was saved. Shorten it and send it again.", e.Size, e.Limit)
	}
	return fmt.Sprintf("An organization has at most %d agent users. Nothing was saved. Delete one that is not used.", e.Limit)
}

// AgentUser is a member of one organization that is not a person: no email, no
// identity, no seat. It acts only through the keys made for it.
type AgentUser struct {
	ID        string
	Name      string
	CreatedAt time.Time
}

// AgentUserDeleted is what an app does when an agent user goes: revoke its keys.
type AgentUserDeleted func(ctx context.Context, tenantID, userID string) error

var (
	agentUserDeletedMu sync.RWMutex
	agentUserDeleted   AgentUserDeleted
)

// RegisterAgentUserDeleted installs or replaces the hook; call it at boot.
func RegisterAgentUserDeleted(f AgentUserDeleted) {
	agentUserDeletedMu.Lock()
	defer agentUserDeletedMu.Unlock()
	agentUserDeleted = f
}

type AgentUserService struct{ store *db.Store }

func NewAgentUserService(store *db.Store) *AgentUserService { return &AgentUserService{store: store} }

// Create adds an agent user to the tenant. It asks no seat guard and sends
// nothing: there is nobody to pay for or to write to.
func (s *AgentUserService) Create(ctx context.Context, tenantID, name, createdBy string) (AgentUser, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.ContainsRune(name, 0) {
		return AgentUser{}, ErrAgentUserUnnamed
	}
	if n := utf8.RuneCountInString(name); n > MaxAgentUserName {
		return AgentUser{}, AgentUserLimitError{Field: "name", Size: n, Limit: MaxAgentUserName}
	}
	var out AgentUser
	err := pgx.BeginFunc(ctx, s.store.ConnPool, func(tx pgx.Tx) error {
		q := s.store.WithTx(tx)
		if _, err := q.LockTenantForAgentUsers(ctx, tenantID); err != nil {
			return err
		}
		have, err := q.ListAgentUsers(ctx, tenantID)
		if err != nil {
			return err
		}
		if len(have) >= MaxAgentUsers {
			return AgentUserLimitError{Field: "agentUsers", Size: len(have) + 1, Limit: MaxAgentUsers}
		}
		u, err := q.CreateAgentUser(ctx, repository.CreateAgentUserParams{
			ID: uuid.NewString(), TenantID: tenantID, CreatedBy: createdBy,
			Profile: subentity.UserProfile{Name: name},
		})
		if err != nil {
			return err
		}
		out = AgentUser{ID: u.ID, Name: u.Profile.Name, CreatedAt: u.CreatedAt}
		return recordAgentUser(ctx, tx, tenantID, u.ID, "created")
	})
	return out, err
}

// List answers the tenant's agent users, oldest first.
func (s *AgentUserService) List(ctx context.Context, tenantID string) ([]AgentUser, error) {
	rows, err := s.store.ListAgentUsers(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	out := make([]AgentUser, len(rows))
	for i, r := range rows {
		out[i] = AgentUser{ID: r.ID, Name: r.Profile.Name, CreatedAt: r.CreatedAt}
	}
	return out, nil
}

// Delete ends the membership, which is what every key follows, and has the app
// revoke the keys. The user's row stays: its name is on what it did.
func (s *AgentUserService) Delete(ctx context.Context, tenantID, id string) error {
	return pgx.BeginFunc(ctx, s.store.ConnPool, func(tx pgx.Tx) error {
		n, err := s.store.WithTx(tx).EndAgentUser(ctx, repository.EndAgentUserParams{ID: id, TenantID: tenantID})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrAgentUserNotFound
		}
		agentUserDeletedMu.RLock()
		deleted := agentUserDeleted
		agentUserDeletedMu.RUnlock()
		if deleted != nil {
			if err := deleted(ctx, tenantID, id); err != nil {
				return fmt.Errorf("revoke the agent user's keys: %w", err)
			}
		}
		return recordAgentUser(ctx, tx, tenantID, id, "deleted")
	})
}

func recordAgentUser(ctx context.Context, tx pgx.Tx, tenantID, id, what string) error {
	return activity.Record(ctx, tx, activity.Event{
		TenantID: tenantID, Action: "agent_user." + what,
		Target: activity.Ref{Kind: "agent_user", ID: id},
	})
}

// RefuseAgentUser is ErrAgentUser when userID is an agent user. Everything that
// changes a person's roles, organizations or identity asks it first.
func RefuseAgentUser(ctx context.Context, store *db.Store, userID string) error {
	agent, err := store.IsAgentUser(ctx, userID)
	if err != nil {
		return err
	}
	if agent {
		return ErrAgentUser
	}
	return nil
}

func userKind(kind string) *core.UserKind {
	k := core.UserKind(kind)
	return &k
}
