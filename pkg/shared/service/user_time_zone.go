package service

import (
	"context"
	"errors"
	"fmt"
	"time"
	_ "time/tzdata" // validation must not depend on the image shipping zoneinfo

	"github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/jackc/pgx/v5/pgtype"
)

var (
	ErrInvalidTimeZone = errors.New("not an IANA time zone name")
	ErrNoTimeZone      = errors.New("a time zone is required unless automatic")
)

// validTimeZone rejects what time.LoadLocation accepts beyond IANA names: "" and "Local".
func validTimeZone(name string) error {
	if name == "" || name == "Local" {
		return fmt.Errorf("%w: %q", ErrInvalidTimeZone, name)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("%w: %q", ErrInvalidTimeZone, name)
	}
	return nil
}

// DetectTimeZone stores the zone the browser reports, only while the user's
// zone is automatic and only when it differs from the stored one.
func (uh *SharedUserService) DetectTimeZone(ctx context.Context, userID string, timeZone string) error {
	if err := validTimeZone(timeZone); err != nil {
		return err
	}
	if _, err := uh.store.DetectSharedTimeZone(ctx, repository.DetectSharedTimeZoneParams{
		ID:       userID,
		TimeZone: timeZone,
	}); err != nil {
		return fmt.Errorf("service.DetectTimeZone: %w", err)
	}
	return nil
}

// SetTimeZone stores the zone the user picked; a nil timeZone keeps the stored one.
func (uh *SharedUserService) SetTimeZone(ctx context.Context, userID string, timeZone *string, automatic bool) (core.MeTimeZone, error) {
	zone := pgtype.Text{}
	if timeZone != nil {
		if err := validTimeZone(*timeZone); err != nil {
			return core.MeTimeZone{}, err
		}
		zone = pgtype.Text{String: *timeZone, Valid: true}
	} else if !automatic {
		return core.MeTimeZone{}, ErrNoTimeZone
	}
	row, err := uh.store.SetSharedTimeZone(ctx, repository.SetSharedTimeZoneParams{
		ID:        userID,
		TimeZone:  zone,
		Automatic: automatic,
	})
	if err != nil {
		return core.MeTimeZone{}, fmt.Errorf("service.SetTimeZone: %w", err)
	}
	return core.MeTimeZone{TimeZone: nonEmpty(row.TimeZone), Automatic: row.Automatic}, nil
}

func (uh *SharedUserService) ZonesOf(ctx context.Context, tenantID string, userIDs []string) (map[string]string, error) {
	zones, err := uh.getStrategy(tenantID).ZonesOf(ctx, uh.store, userIDs)
	if err != nil {
		return nil, fmt.Errorf("service.ZonesOf: %w", err)
	}
	return zones, nil
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
