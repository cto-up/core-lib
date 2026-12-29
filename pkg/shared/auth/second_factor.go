package auth

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

// SecondFactorReader is a provider that knows how a session signed in.
type SecondFactorReader interface {
	GetSessionAALInfo(c *gin.Context) (*AALInfo, error)
}

// RequireRecentSecondFactor lets through only a person who gave a second
// factor in the last 15 minutes. Someone who has none is refused with the same
// code: the frontend's dialog then sends them to their Security page. It writes
// the response and returns false when the request must stop.
func RequireRecentSecondFactor(c *gin.Context, provider AuthProvider) bool {
	info, ok := sessionAAL(c, provider)
	if !ok {
		return false
	}
	if info.Current == "aal2" && info.IsAAL2Recent {
		return true
	}
	refuseSecondFactor(c)
	return false
}

// RequireSecondFactorIfAny is RequireRecentSecondFactor for a person's own
// account: someone who has no second factor passes.
func RequireSecondFactorIfAny(c *gin.Context, provider AuthProvider) bool {
	info, ok := sessionAAL(c, provider)
	if !ok {
		return false
	}
	if info.Available != "aal2" || (info.Current == "aal2" && info.IsAAL2Recent) {
		return true
	}
	refuseSecondFactor(c)
	return false
}

func refuseSecondFactor(c *gin.Context) {
	c.AbortWithStatusJSON(http.StatusForbidden, NewAuthError(ErrorCodeSessionAAL2Required, "MFA verification required for this operation"))
}

func sessionAAL(c *gin.Context, provider AuthProvider) (*AALInfo, bool) {
	// A cookie sent beside an API key says nothing about who holds the key.
	if _, isToken := c.Get("api_token"); isToken {
		c.AbortWithStatusJSON(http.StatusForbidden, NewAuthError(ErrorCodeForbidden, "Only a signed-in person can do this, not an API key"))
		return nil, false
	}
	reader, ok := provider.(SecondFactorReader)
	if !ok {
		c.AbortWithStatusJSON(http.StatusNotImplemented, NewAuthError("not_supported", "The authentication provider has no second factors"))
		return nil, false
	}
	info, err := reader.GetSessionAALInfo(c)
	if err != nil {
		log.Err(err).Msg("Failed to get AAL info")
		status := http.StatusServiceUnavailable
		if IsUnauthorized(err) {
			status = http.StatusUnauthorized
		}
		c.AbortWithStatusJSON(status, gin.H{"status": status, "message": http.StatusText(status)})
		return nil, false
	}
	return info, true
}
