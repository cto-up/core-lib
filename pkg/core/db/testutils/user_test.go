//go:build testutils

package testutils

import (
	"context"
	"fmt"
	"testing"

	"github.com/cto-up/core-lib/internal/testutils"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
)

func Test_CreateUser(t *testing.T) {
	params := repository.CreateUserByTenantParams{
		ID: testutils.RandomOwner(),
		Profile: subentity.UserProfile{
			About:     testutils.RandomAbout(),
			Interests: testutils.RandomInterests(1, 3),
		},
		TenantID: testutils.RandomTenant(),
	}

	user, err := testStore.CreateUserByTenant(context.Background(), params)
	require.NoError(t, err)
	require.NotEmpty(t, user)
	require.Equal(t, params.ID, user.ID)
	require.Equal(t, params.Profile.Interests, user.Profile.Interests)
	require.Equal(t, params.Profile.About, user.Profile.About)
	require.NotZero(t, user.ID)
	require.NotZero(t, user.CreatedAt)

}

func createRandomUser(tenantID string, t *testing.T) repository.CoreUser {
	params := repository.CreateUserByTenantParams{
		ID: testutils.RandomOwner(),
		Profile: subentity.UserProfile{
			About:     testutils.RandomAbout(),
			Interests: testutils.RandomInterests(1, 3),
		},
		TenantID: tenantID,
	}

	user, err := testStore.CreateUserByTenant(context.Background(), params)
	require.NoError(t, err)
	require.NotEmpty(t, user)
	require.Equal(t, params.ID, user.ID)
	require.Equal(t, params.Profile.Interests, user.Profile.Interests)
	require.Equal(t, params.Profile.About, user.Profile.About)
	require.NotZero(t, user.ID)
	require.NotZero(t, user.CreatedAt)
	return user
}

func Test_GetUser(t *testing.T) {
	tenantID := testutils.RandomTenant()
	user1 := createRandomUser(tenantID, t)
	user2, err := testStore.GetUserByTenantByID(context.Background(), repository.GetUserByTenantByIDParams{
		TenantID: tenantID,
		ID:       user1.ID,
	})
	require.NoError(t, err)
	require.NotEmpty(t, user2)
	require.Equal(t, user1.ID, user2.ID)
	require.Equal(t, user1.Profile.Interests, user2.Profile.Interests)
	require.Equal(t, user1.Profile.About, user2.Profile.About)
	require.Equal(t, user1.ID, user2.ID)
	require.Equal(t, user1.CreatedAt, user2.CreatedAt)
}
func Test_UpdateUser(t *testing.T) {
	tenantID := testutils.RandomTenant()
	user1 := createRandomUser(tenantID, t)

	params := repository.UpdateProfileByTenantParams{
		ID: user1.ID,
		//  to change
		Profile: subentity.UserProfile{
			About:     testutils.RandomAbout(),
			Interests: testutils.RandomInterests(1, 3),
		},
		TenantID: tenantID,
	}
	_, err := testStore.UpdateProfileByTenant(context.Background(), params)
	require.NoError(t, err)

	user2, err := testStore.GetUserByTenantByID(context.Background(), repository.GetUserByTenantByIDParams{
		TenantID: tenantID,
		ID:       user1.ID,
	})
	require.NoError(t, err)
	require.NotEmpty(t, user2)
	require.Equal(t, user1.ID, user2.ID)
	require.Equal(t, user1.ID, user2.ID)
	require.Equal(t, params.Profile.Interests, user2.Profile.Interests)
	require.Equal(t, params.Profile.About, user2.Profile.About)

	require.Equal(t, user1.CreatedAt, user2.CreatedAt)
}
func Test_DeleteUser(t *testing.T) {
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)
	_, err := testStore.DeleteUserByTenant(context.Background(),
		repository.DeleteUserByTenantParams{
			ID:       user.ID,
			TenantID: tenantID,
		},
	)
	require.NoError(t, err)
	user2, err := testStore.GetUserByTenantByID(context.Background(), repository.GetUserByTenantByIDParams{
		TenantID: tenantID,
		ID:       user.ID,
	})
	require.EqualError(t, err, pgx.ErrNoRows.Error())
	require.Empty(t, user2)
}

func Test_DeleteUserFailsWhenNotTheUser(t *testing.T) {
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)

	fmt.Println(user.ID)

	iid := testutils.RandomOwner()
	fmt.Println(iid)

	_, err := testStore.DeleteUserByTenant(context.Background(), repository.DeleteUserByTenantParams{
		ID:       iid,
		TenantID: tenantID,
	})

	require.EqualError(t, err, pgx.ErrNoRows.Error())

	user2, err := testStore.GetUserByTenantByID(context.Background(), repository.GetUserByTenantByIDParams{
		TenantID: tenantID,
		ID:       user.ID,
	})
	require.NoError(t, err)
	require.NotEmpty(t, user2)
}

func Test_GetListUser(t *testing.T) {
	t.Helper()
	tenantID := testutils.RandomTenant()
	for i := 0; i < 10; i++ {
		createRandomUser(tenantID, t)
	}
	params := repository.ListUsersByTenantParams{
		Limit:    5,
		Offset:   5,
		TenantID: tenantID,
	}
	users, err := testStore.ListUsersByTenant(context.Background(), params)
	require.NoError(t, err)
	require.Len(t, users, 5)

	for _, user := range users {
		require.NotEmpty(t, user)
	}
}

func storedZone(t *testing.T, tenantID, userID string) (string, *bool) {
	user, err := testStore.GetUserByTenantByID(context.Background(), repository.GetUserByTenantByIDParams{
		TenantID: tenantID,
		ID:       userID,
	})
	require.NoError(t, err)
	return user.Profile.TimeZone, user.Profile.TimeZoneAutomatic
}

func detect(t *testing.T, userID, zone string) int64 {
	n, err := testStore.DetectSharedTimeZone(context.Background(), repository.DetectSharedTimeZoneParams{
		ID: userID, TimeZone: zone,
	})
	require.NoError(t, err)
	return n
}

// office#304: a detected zone is stored while automatic, ignored once a zone
// is picked, and stored again once Automatic is picked.
func Test_DetectTimeZone_OnlyWhileAutomatic(t *testing.T) {
	ctx := context.Background()
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)

	require.EqualValues(t, 1, detect(t, user.ID, "Europe/Paris"))
	zone, automatic := storedZone(t, tenantID, user.ID)
	require.Equal(t, "Europe/Paris", zone)
	require.NotNil(t, automatic)
	require.True(t, *automatic)

	require.EqualValues(t, 0, detect(t, user.ID, "Europe/Paris"), "the same zone is not written again")
	require.EqualValues(t, 1, detect(t, user.ID, "America/New_York"))

	picked, err := testStore.SetSharedTimeZone(ctx, repository.SetSharedTimeZoneParams{
		ID: user.ID, TimeZone: pgtype.Text{String: "Asia/Tokyo", Valid: true}, Automatic: false,
	})
	require.NoError(t, err)
	require.Equal(t, repository.SetSharedTimeZoneRow{TimeZone: "Asia/Tokyo", Automatic: false}, picked)

	require.EqualValues(t, 0, detect(t, user.ID, "Europe/Paris"), "a picked zone is not replaced")
	zone, _ = storedZone(t, tenantID, user.ID)
	require.Equal(t, "Asia/Tokyo", zone)

	resumed, err := testStore.SetSharedTimeZone(ctx, repository.SetSharedTimeZoneParams{
		ID: user.ID, Automatic: true,
	})
	require.NoError(t, err)
	require.Equal(t, repository.SetSharedTimeZoneRow{TimeZone: "Asia/Tokyo", Automatic: true}, resumed, "no zone given keeps the stored one")

	require.EqualValues(t, 1, detect(t, user.ID, "Europe/Paris"))
	zone, _ = storedZone(t, tenantID, user.ID)
	require.Equal(t, "Europe/Paris", zone)
}

// office#304: a profile save without the zone keys used to drop them.
func Test_UpdateProfile_KeepsTimeZone(t *testing.T) {
	ctx := context.Background()
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)
	_, err := testStore.SetSharedTimeZone(ctx, repository.SetSharedTimeZoneParams{
		ID: user.ID, TimeZone: pgtype.Text{String: "Asia/Tokyo", Valid: true}, Automatic: false,
	})
	require.NoError(t, err)

	_, err = testStore.UpdateSharedProfile(ctx, repository.UpdateSharedProfileParams{
		ID: user.ID, Profile: subentity.UserProfile{Name: "Ada"},
	})
	require.NoError(t, err)
	zone, automatic := storedZone(t, tenantID, user.ID)
	require.Equal(t, "Asia/Tokyo", zone)
	require.NotNil(t, automatic)
	require.False(t, *automatic)

	_, err = testStore.UpdateProfileByTenant(ctx, repository.UpdateProfileByTenantParams{
		ID: user.ID, TenantID: tenantID, Profile: subentity.UserProfile{Name: "Ada L."},
	})
	require.NoError(t, err)
	user2, err := testStore.GetUserByTenantByID(ctx, repository.GetUserByTenantByIDParams{TenantID: tenantID, ID: user.ID})
	require.NoError(t, err)
	require.Equal(t, "Ada L.", user2.Profile.Name)
	require.Equal(t, "Asia/Tokyo", user2.Profile.TimeZone)
	require.False(t, *user2.Profile.TimeZoneAutomatic)
}

// A user with no zone gets none from a profile save either.
func Test_UpdateProfile_WithoutStoredZoneAddsNone(t *testing.T) {
	ctx := context.Background()
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)
	_, err := testStore.UpdateSharedProfile(ctx, repository.UpdateSharedProfileParams{
		ID: user.ID, Profile: subentity.UserProfile{Name: "Ben"},
	})
	require.NoError(t, err)
	zone, automatic := storedZone(t, tenantID, user.ID)
	require.Empty(t, zone)
	require.Nil(t, automatic)
}

// office#908: theme and locale are written only by SetSharedPreferences, and
// a profile save, shared or isolated, keeps them.
func Test_UpdateProfile_KeepsPreferences(t *testing.T) {
	ctx := context.Background()
	tenantID := testutils.RandomTenant()
	user := createRandomUser(tenantID, t)
	saved, err := testStore.SetSharedPreferences(ctx, repository.SetSharedPreferencesParams{
		ID: user.ID, Theme: pgtype.Text{String: "dark", Valid: true}, Locale: pgtype.Text{String: "fr", Valid: true},
	})
	require.NoError(t, err)
	require.Equal(t, repository.SetSharedPreferencesRow{Theme: "dark", Locale: "fr"}, saved)

	kept, err := testStore.SetSharedPreferences(ctx, repository.SetSharedPreferencesParams{
		ID: user.ID, Locale: pgtype.Text{String: "en-US", Valid: true},
	})
	require.NoError(t, err)
	require.Equal(t, repository.SetSharedPreferencesRow{Theme: "dark", Locale: "en-US"}, kept, "an omitted theme is left as stored")

	_, err = testStore.UpdateSharedProfile(ctx, repository.UpdateSharedProfileParams{
		ID: user.ID, Profile: subentity.UserProfile{Name: "Ada", Theme: "light", Locale: "de"},
	})
	require.NoError(t, err)
	_, err = testStore.UpdateProfileByTenant(ctx, repository.UpdateProfileByTenantParams{
		ID: user.ID, TenantID: tenantID, Profile: subentity.UserProfile{Name: "Ada L."},
	})
	require.NoError(t, err)
	got, err := testStore.GetUserByTenantByID(ctx, repository.GetUserByTenantByIDParams{TenantID: tenantID, ID: user.ID})
	require.NoError(t, err)
	require.Equal(t, "Ada L.", got.Profile.Name)
	require.Equal(t, "dark", got.Profile.Theme)
	require.Equal(t, "en-US", got.Profile.Locale)
}
