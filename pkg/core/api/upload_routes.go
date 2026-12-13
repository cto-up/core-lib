package core

const maxUserImportBytes = 1 << 20

// UploadRoutes are core-lib's routes that take a file, with its largest size in
// bytes. The server lets their body through up to it; the handler checks the file.
func UploadRoutes() map[string]int64 {
	return map[string]int64{
		"POST /api/v1/me/profile/picture":                maxPictureBytes,
		"POST /api/v1/tenant/pictures/logo":              maxPictureBytes,
		"POST /api/v1/tenant/pictures/background":        maxPictureBytes,
		"POST /api/v1/tenant/pictures/background-mobile": maxPictureBytes,
		"POST /api/v1/users/import":                      maxUserImportBytes,
	}
}
