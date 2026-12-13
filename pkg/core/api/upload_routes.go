package core

const (
	maxProfilePictureBytes = 5 << 20
	maxUserImportBytes     = 1 << 20
)

// UploadRoutes are core-lib's routes that take a file, with its largest size in
// bytes. The server lets their body through up to it; the handler checks the file.
func UploadRoutes() map[string]int64 {
	return map[string]int64{
		"POST /api/v1/me/profile/picture":                maxProfilePictureBytes,
		"POST /api/v1/tenant/pictures/logo":              maxTenantPictureBytes,
		"POST /api/v1/tenant/pictures/background":        maxTenantPictureBytes,
		"POST /api/v1/tenant/pictures/background-mobile": maxTenantPictureBytes,
		"POST /api/v1/users/import":                      maxUserImportBytes,
	}
}
