//go:build testutils

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/core/db/testutils"
)

func TestValidTimeZone(t *testing.T) {
	for _, zone := range []string{"Europe/Paris", "America/New_York", "Asia/Tokyo", "UTC"} {
		require.NoError(t, validTimeZone(zone), zone)
	}
	for _, zone := range []string{"Mars/Olympus", "", "Local", "../etc/passwd"} {
		require.ErrorIs(t, validTimeZone(zone), ErrInvalidTimeZone, zone)
	}
}

// office#304: ZonesOf returns the known zones of the given users, scoped to
// the tenant's active members under the tenant strategy.
func TestZonesOf_BothStrategies(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	svc := NewSharedUserService(store, nil)

	for _, id := range []string{"acme-304", "other-304"} {
		_, err := store.CreateTenant(ctx, repository.CreateTenantParams{UserID: "owner", TenantID: id, Name: id, Subdomain: id})
		require.NoError(t, err)
	}
	member := func(id, tenantID string) {
		_, err := store.CreateSharedUserWithTenant(ctx, repository.CreateSharedUserWithTenantParams{
			ID: id, Email: id + "@example.com", TenantID: tenantID, TenantRoles: []string{"USER"},
		})
		require.NoError(t, err)
	}
	member("ada-304", "acme-304")
	member("ben-304", "acme-304")
	member("carl-304", "other-304")

	zone := "Asia/Tokyo"
	_, err := svc.SetTimeZone(ctx, "ada-304", &zone, false)
	require.NoError(t, err)
	require.NoError(t, svc.DetectTimeZone(ctx, "carl-304", "Europe/Paris"))

	users := []string{"ada-304", "ben-304", "carl-304", "nobody-304"}

	zones, err := svc.ZonesOf(ctx, "acme-304", users)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ada-304": "Asia/Tokyo"}, zones)

	zones, err = svc.ZonesOf(ctx, "", users)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ada-304": "Asia/Tokyo", "carl-304": "Europe/Paris"}, zones)
}

func TestSetTimeZone_RefusesWithoutWriting(t *testing.T) {
	store := testutils.NewTestStore(t)
	ctx := context.Background()
	svc := NewSharedUserService(store, nil)
	_, err := store.CreateSharedUser(ctx, repository.CreateSharedUserParams{ID: "dan-304"})
	require.NoError(t, err)

	bad := "Mars/Olympus"
	_, err = svc.SetTimeZone(ctx, "dan-304", &bad, false)
	require.ErrorIs(t, err, ErrInvalidTimeZone)
	_, err = svc.SetTimeZone(ctx, "dan-304", nil, false)
	require.ErrorIs(t, err, ErrNoTimeZone)
	require.ErrorIs(t, svc.DetectTimeZone(ctx, "dan-304", bad), ErrInvalidTimeZone)

	user, err := store.GetSharedUserByID(ctx, "dan-304")
	require.NoError(t, err)
	require.Empty(t, user.Profile.TimeZone)
	require.Nil(t, user.Profile.TimeZoneAutomatic)
}
