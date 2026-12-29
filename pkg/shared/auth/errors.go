package auth

import (
	"encoding/json"
	"errors"
	"net/http"

	ory "github.com/ory/kratos-client-go"
	"github.com/rs/zerolog/log"
)

// Common error types
type AuthError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Status is the HTTP status the provider answered, when it answered.
	Status int `json:"-"`
}

func (e *AuthError) Error() string {
	return e.Code + ": " + e.Message
}

// Error codes
const (
	ErrorCodeEmailAlreadyExists  = "email-already-exists"
	ErrorCodeInvalidPassword     = "invalid-password"
	ErrorCodeTenantNotFound      = "tenant-not-found"
	ErrorCodeSessionAAL2Required = "session_aal2_required"
	ErrorCodeMFANotConfigured    = "mfa_not_configured"
	// ErrorCodeMFARequired: the tenant requires a second factor and this person
	// has none. The frontend opens the Security page, where they add one.
	ErrorCodeMFARequired  = "mfa_required"
	ErrorCodeInvalidToken = "invalid_token"
	ErrorCodeUserNotFound = "user_not_found"
	ErrorCodeUnauthorized = "unauthorized"
	ErrorCodeForbidden    = "forbidden"
)

// Helper functions for error checking
func IsUserNotFound(err error) bool {
	if authErr, ok := err.(*AuthError); ok {
		return authErr.Code == ErrorCodeUserNotFound
	}
	return false
}

// IsUnavailable reports whether the provider could not answer at all (a
// network failure) or failed on its side (5xx), as opposed to refusing the
// credential. A caller tells the two apart so an outage is never shown as
// "please sign in again".
func IsUnavailable(err error) bool {
	var authErr *AuthError
	if !errors.As(err, &authErr) {
		return false
	}
	return authErr.Code == "unknown-error" || authErr.Status >= 500
}

// IsUnauthorized reports whether the provider refused the credential itself.
func IsUnauthorized(err error) bool {
	var authErr *AuthError
	return errors.As(err, &authErr) && (authErr.Code == ErrorCodeUnauthorized || authErr.Status == http.StatusUnauthorized)
}

func IsEmailAlreadyExists(err error) bool {
	if authErr, ok := err.(*AuthError); ok {
		return authErr.Code == ErrorCodeEmailAlreadyExists
	}
	return false
}

func ConvertKratosError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *ory.GenericOpenAPIError
	if !errors.As(err, &apiErr) {
		log.Err(err).Msg("Non-Kratos error encountered")
		return &AuthError{
			Code:    "unknown-error",
			Message: err.Error(),
		}
	}

	// Default values
	errorCode := "kratos-error"
	message := apiErr.Error()
	status := 0

	// 1. Try to get ID from the Model
	model := apiErr.Model()
	if model != nil {
		// Kratos often uses ErrorGeneric for API errors
		if eg, ok := model.(ory.ErrorGeneric); ok {
			if eg.Error.Id != nil {
				errorCode = *eg.Error.Id
			}
			message = eg.Error.Message
			if eg.Error.Reason != nil {
				message += " reason: " + *eg.Error.Reason
			}
			if eg.Error.Code != nil {
				status = int(*eg.Error.Code)
			}
			// A 409 on identity creation means the email is already taken.
			// Map it to a stable code with a user-friendly message instead of
			// leaking Kratos' internal "identity conflicts" wording.
			if eg.Error.Code != nil && *eg.Error.Code == 409 {
				return &AuthError{
					Code:    ErrorCodeEmailAlreadyExists,
					Message: "A user with this email address already exists.",
				}
			}
			// Kratos answers a missing identity with a bare 404 carrying no
			// error id, so without this it fell through as a generic
			// "kratos-error: Unable to locate the resource". Callers that
			// legitimately tolerate a missing identity — every deletion path —
			// test IsUserNotFound, and so were failing on rows whose identity
			// no longer exists.
			if eg.Error.Code != nil && *eg.Error.Code == 404 {
				return &AuthError{
					Code:    ErrorCodeUserNotFound,
					Message: "No such user at the authentication provider.",
				}
			}
		} else if fe, ok := model.(ory.FlowError); ok {
			// Some flows (like settings/login) return FlowError
			if fe.Id != "" {
				errorCode = fe.Id
			}
		}
	}

	// 2. Fallback: If Code is still generic, try parsing the raw JSON body
	// (Useful if the SDK model mapping fails)
	if errorCode == "kratos-error" {
		var raw struct {
			Error struct {
				ID   string `json:"id"`
				Code int64  `json:"code"`
			} `json:"error"`
			ID string `json:"id"` // Some responses have ID at top level
		}
		if jsonErr := json.Unmarshal(apiErr.Body(), &raw); jsonErr == nil {
			if status == 0 {
				status = int(raw.Error.Code)
			}
			if raw.Error.Code == 409 {
				return &AuthError{
					Code:    ErrorCodeEmailAlreadyExists,
					Message: "A user with this email address already exists.",
				}
			}
			if raw.Error.Code == 404 {
				return &AuthError{
					Code:    ErrorCodeUserNotFound,
					Message: "No such user at the authentication provider.",
				}
			}
			if raw.Error.ID != "" {
				errorCode = raw.Error.ID
			} else if raw.ID != "" {
				errorCode = raw.ID
			}
		}
	}

	return &AuthError{
		Code:    errorCode,
		Message: message,
		Status:  status,
	}
}

// NewAuthError creates a new AuthError
func NewAuthError(code, message string) *AuthError {
	return &AuthError{
		Code:    code,
		Message: message,
	}
}
