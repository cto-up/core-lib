package service

import (
	"slices"

	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
)

// CheckProfile refuses a profile the database cannot store.
func CheckProfile(p subentity.UserProfile) error {
	return inputlimit.NoHidden(slices.Concat(
		[]string{p.Name, p.Title, p.About, p.PictureURL, p.BackgroundPictureURL, p.PhoneNumber, p.Function, p.Company},
		p.SocialMedias, p.Interests, p.Skills,
	)...)
}
