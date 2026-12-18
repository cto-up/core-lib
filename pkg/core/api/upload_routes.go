package core

// UploadRoutes are core-lib's routes that take a file. Each one cuts its body
// at its own limit and says what to do, so the server leaves them alone.
func UploadRoutes() map[string]bool {
	return map[string]bool{
		"POST /api/v1/me/profile/picture":                true,
		"POST /api/v1/users/agents/:id/picture":          true,
		"POST /api/v1/tenant/pictures/logo":              true,
		"POST /api/v1/tenant/pictures/background":        true,
		"POST /api/v1/tenant/pictures/background-mobile": true,
		"POST /api/v1/users/import":                      true,
	}
}
