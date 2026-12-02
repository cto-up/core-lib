package core

import (
	"net/http"

	"github.com/cto-up/core-lib/api/helpers"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/auth/kratos"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
)

// MFAHandler handles MFA-related endpoints
type MFAHandler struct {
	authProvider auth.AuthProvider
}

// NewMFAHandler creates a new MFA handler
func NewMFAHandler(authProvider auth.AuthProvider) *MFAHandler {
	return &MFAHandler{
		authProvider: authProvider,
	}
}

// GetMFAStatus returns the MFA configuration status for the current user
// (GET /api/v1/mfa/status)
func (h *MFAHandler) GetMFAStatus(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	// Check if provider is Kratos
	kratosProvider, ok := h.authProvider.(*kratos.KratosAuthProvider)
	if !ok {
		logger.Error().Msg("MFA is only supported with Kratos authentication provider")
		c.JSON(http.StatusNotImplemented, gin.H{
			"error":   "not_supported",
			"message": "MFA is only supported with Kratos authentication provider",
		})
		return
	}

	status, err := kratosProvider.GetMFAStatus(c)
	if err != nil {
		logger.Err(err).Msg("Failed to get MFA status")

		// Check error type
		if authErr, ok := err.(*auth.AuthError); ok {
			if authErr.Code == "unauthorized" {
				logger.Err(err).Msg("User is not authorized to access MFA status")
				c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(err))
				return
			}
		}

		logger.Err(err).Msg("Failed to get MFA status")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, status)
}

// InitializeSettingsFlow creates a new settings flow for MFA configuration
// (POST /api/v1/mfa/settings/init)
func (h *MFAHandler) InitializeSettingsFlow(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	// Check if provider is Kratos
	kratosProvider, ok := h.authProvider.(*kratos.KratosAuthProvider)
	if !ok {
		logger.Error().Msg("MFA is only supported with Kratos authentication provider")
		c.JSON(http.StatusNotImplemented, gin.H{
			"error":   "not_supported",
			"message": "MFA is only supported with Kratos authentication provider",
		})
		return
	}

	flow, err := kratosProvider.InitializeSettingsFlow(c)
	if err != nil {
		logger.Err(err).Msg("Failed to initialize settings flow")

		// Check error type
		if authErr, ok := err.(*auth.AuthError); ok {
			if authErr.Code == "unauthorized" {
				c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(err))
				return
			}
		}

		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, flow)
}

// DisableWebAuthn completely removes all WebAuthn credentials for the current user
// (DELETE /api/v1/mfa/webauthn)
func (h *MFAHandler) DisableWebAuthn(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	// Check if provider is Kratos
	kratosProvider, ok := h.authProvider.(*kratos.KratosAuthProvider)
	if !ok {
		logger.Error().Msg("MFA is only supported with Kratos authentication provider")
		c.JSON(http.StatusNotImplemented, gin.H{
			"error":   "not_supported",
			"message": "MFA is only supported with Kratos authentication provider",
		})
		return
	}

	if !requireRecentSecondFactor(c, kratosProvider) {
		return
	}

	err := kratosProvider.DisableWebAuthn(c)
	if err != nil {
		logger.Err(err).Msg("Failed to disable WebAuthn")

		// Check error type
		if authErr, ok := err.(*auth.AuthError); ok {
			if authErr.Code == "unauthorized" {
				c.JSON(http.StatusUnauthorized, helpers.ErrorResponse(err))
				return
			}
		}

		c.JSON(http.StatusInternalServerError, gin.H{
			"error":   "internal_error",
			"message": "Failed to disable WebAuthn",
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message": "WebAuthn disabled successfully",
	})
}

// requireRecentSecondFactor refuses a user who has a second factor and has not
// given it in the last 15 minutes. The removal goes through Kratos' admin API,
// which applies none of the checks of its settings flow. It writes the response
// and returns false when the request must stop.
func requireRecentSecondFactor(c *gin.Context, provider *kratos.KratosAuthProvider) bool {
	info, err := provider.GetSessionAALInfo(c)
	if err != nil {
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("Failed to get AAL info")
		status := http.StatusServiceUnavailable
		if auth.IsUnauthorized(err) {
			status = http.StatusUnauthorized
		}
		c.JSON(status, helpers.ErrorResponse(err))
		return false
	}
	if info.Available != "aal2" || (info.Current == "aal2" && info.SecondFactorRecent) {
		return true
	}
	c.JSON(http.StatusForbidden, auth.NewAuthError(
		auth.ErrorCodeSessionAAL2Required,
		"MFA verification required for this operation",
	))
	return false
}
