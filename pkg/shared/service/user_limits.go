package service

import (
	"net/mail"
	"net/url"
	"slices"

	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/repository/subentity"
)

const (
	maxEmailChars        = 254
	maxPersonNameChars   = 100
	maxProfileTextChars  = 100
	maxPhoneChars        = 30
	maxAboutChars        = 2000
	maxProfileListItems  = 50
	maxProfileEntryChars = 100
	maxPictureURLChars   = 2048
)

// CheckEmail refuses an address over its limit, or that is not one.
func CheckEmail(email string) error {
	if err := inputlimit.NoHidden(email); err != nil {
		return err
	}
	if err := inputlimit.Text("email", email, maxEmailChars); err != nil {
		return err
	}
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email {
		return inputlimit.InvalidFormatError{Field: "email", Rule: "must be a valid address"}
	}
	return nil
}

// FitPersonName shortens a name nobody typed, such as an address used as one.
func FitPersonName(name string) string {
	if r := []rune(name); len(r) > maxPersonNameChars {
		return string(r[:maxPersonNameChars])
	}
	return name
}

func checkPersonName(name, current string) error {
	if err := inputlimit.NoHidden(name); err != nil {
		return err
	}
	return inputlimit.TextEdit("name", name, current, maxPersonNameChars)
}

// CheckProfile refuses a profile over a limit, or that the database cannot
// store. What current already holds over a limit may stay or get shorter.
func CheckProfile(p, current subentity.UserProfile) error {
	if err := inputlimit.NoHidden(slices.Concat(
		[]string{p.Title, p.About, p.PictureURL, p.BackgroundPictureURL, p.PhoneNumber, p.Function, p.Company},
		p.SocialMedias, p.Interests, p.Skills,
	)...); err != nil {
		return err
	}
	if err := checkPersonName(p.Name, current.Name); err != nil {
		return err
	}
	for _, t := range []struct {
		field, text, current string
		limit                int
	}{
		{"title", p.Title, current.Title, maxProfileTextChars},
		{"function", p.Function, current.Function, maxProfileTextChars},
		{"company", p.Company, current.Company, maxProfileTextChars},
		{"phoneNumber", p.PhoneNumber, current.PhoneNumber, maxPhoneChars},
		{"about", p.About, current.About, maxAboutChars},
	} {
		if err := inputlimit.TextEdit(t.field, t.text, t.current, t.limit); err != nil {
			return err
		}
	}
	if err := checkPictureURL("pictureURL", p.PictureURL, current.PictureURL); err != nil {
		return err
	}
	if err := checkPictureURL("backgroundPictureURL", p.BackgroundPictureURL, current.BackgroundPictureURL); err != nil {
		return err
	}
	for _, l := range []struct {
		field         string
		list, current []string
	}{
		{"interests", p.Interests, current.Interests},
		{"skills", p.Skills, current.Skills},
		{"socialMedias", p.SocialMedias, current.SocialMedias},
	} {
		if err := checkProfileList(l.field, l.list, l.current); err != nil {
			return err
		}
	}
	return nil
}

func checkPictureURL(field, address, current string) error {
	if address == "" || address == current {
		return nil
	}
	if err := inputlimit.Text(field, address, maxPictureURLChars); err != nil {
		return err
	}
	if u, err := url.Parse(address); err != nil || u.Scheme != "https" || u.Host == "" {
		return inputlimit.InvalidFormatError{Field: field, Rule: "must be an address that starts with https://"}
	}
	return nil
}

func checkProfileList(field string, list, current []string) error {
	if len(list) > len(current) {
		if err := inputlimit.Items(field, len(list), maxProfileListItems); err != nil {
			return err
		}
	}
	for _, entry := range list {
		if slices.Contains(current, entry) {
			continue
		}
		if err := inputlimit.Text(field, entry, maxProfileEntryChars); err != nil {
			return err
		}
	}
	return nil
}
