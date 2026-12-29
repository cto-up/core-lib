package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

const (
	AUTH_CURRENT_AAL_KEY   = "auth_current_aal"   // Current session AAL
	AUTH_AVAILABLE_AAL_KEY = "auth_available_aal" // Highest AAL user can achieve
	AUTH_AAL_INFO_KEY      = "auth_aal_info"      // Complete AAL info
)

// AALInfo contains both current and available AAL levels
type AALInfo struct {
	Current      string // Current session AAL (aal1 or aal2)
	Available    string // Highest AAL user can achieve (aal1 or aal2)
	CanUpgrade   bool   // True if user has MFA configured but not verified in session
	IsAAL2Recent bool   // True if user recently verified AAL2 (used for grace periods)
}

// auth_aal_reader holds the SecondFactorReader of a signed-in request.
const authAALReaderKey = "auth_aal_reader"

// SetAALReader lets GetAALInfo and RequireAAL2StepUp read the session's level
// when a handler asks for it.
func SetAALReader(c *gin.Context, reader SecondFactorReader) { c.Set(authAALReaderKey, reader) }

func readAALInfo(c *gin.Context) (*AALInfo, error) {
	if info, ok := c.Value(AUTH_AAL_INFO_KEY).(*AALInfo); ok {
		return info, nil
	}
	if reader, ok := c.Value(authAALReaderKey).(SecondFactorReader); ok {
		return reader.GetSessionAALInfo(c)
	}
	return &AALInfo{Current: "aal1", Available: "aal1"}, nil
}

// GetAALInfo returns the session's AAL information, a password-only session
// when it cannot be read.
func GetAALInfo(c *gin.Context) *AALInfo {
	info, err := readAALInfo(c)
	if err != nil {
		return &AALInfo{Current: "aal1", Available: "aal1"}
	}
	return info
}

// RequireAAL2StepUp enforces a step-up to AAL2 (MFA) for a sensitive
// operation. It writes the HTTP response and returns false when the request
// must be blocked; it returns true (and writes nothing) when the caller may
// proceed.
//
// The action ALWAYS requires AAL2 — no graceful degradation. When the session
// is not already aal2:
//
//   - User HAS a second factor available → 403 with the Kratos-shaped body
//     {id: "session_aal2_required"}. Frontends wiring the core-fe-lib axios
//     interceptor recognise exactly that shape, open the AAL2 verification
//     dialog, and retry the original request after the user completes MFA.
//   - User has NO second factor enrolled (cannot reach aal2) → 403 with
//     {id: "mfa_not_configured"} telling them to enable two-factor auth first.
//     Returning session_aal2_required there would loop them into a flow they
//     cannot complete.
func RequireAAL2StepUp(c *gin.Context) bool {
	info, err := readAALInfo(c)
	if err != nil {
		c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"message": "Your sign-in could not be checked; try again"})
		return false
	}
	if info.Current == "aal2" {
		return true
	}

	if info.Available == "aal2" {
		c.JSON(http.StatusForbidden, gin.H{
			"id":      ErrorCodeSessionAAL2Required,
			"code":    ErrorCodeSessionAAL2Required, // what core-fe-lib's interceptor reads
			"message": "This action requires two-factor verification.",
		})
		c.Abort()
		return false
	}

	c.JSON(http.StatusForbidden, gin.H{
		"id":      ErrorCodeMFANotConfigured,
		"message": "This sensitive action requires two-factor authentication. Enable it in your Security settings, then try again.",
	})
	c.Abort()
	return false
}
