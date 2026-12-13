package core

import (
	"net/http"

	"github.com/cto-up/core-lib/pkg/core/db"
	"github.com/cto-up/core-lib/pkg/core/db/repository"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/util"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/oapi-codegen/runtime/types"

	"github.com/cto-up/core-lib/api/helpers"
	api "github.com/cto-up/core-lib/api/openapi/core"
)

const (
	maxTranslationChars = 180
	maxLanguageChars    = 10
)

func checkTranslation(t api.NewTranslation) error {
	if err := inputlimit.NoHidden(t.EntityType, t.Field, t.Language); err != nil {
		return err
	}
	if err := inputlimit.Text("field", t.Field, maxTranslationChars); err != nil {
		return err
	}
	if err := inputlimit.Text("language", t.Language, maxLanguageChars); err != nil {
		return err
	}
	return checkTranslationValue(t.Value)
}

func checkTranslationValue(value string) error {
	if err := inputlimit.NoHidden(value); err != nil {
		return err
	}
	return inputlimit.Text("value", value, maxTranslationChars)
}

// CreateTranslation implements core.ServerInterface.
func (h *TranslationHandler) CreateTranslation(c *gin.Context) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	var request api.CreateTranslationJSONRequestBody
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}

	if helpers.AbortIfRefused(c, checkTranslation(api.NewTranslation(request))) {
		return
	}

	translation, err := h.store.CreateTranslation(c, repository.CreateTranslationParams{
		TenantID:   tenantID.(string),
		EntityType: request.EntityType,
		EntityID:   request.EntityId,
		Field:      request.Field,
		Language:   string(request.Language),
		Value:      request.Value,
	})
	if err != nil {
		logger.Err(err).Msg("Error creating translation")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusCreated, translation)
}

// DeleteTranslation implements core.ServerInterface.
func (h *TranslationHandler) DeleteTranslation(c *gin.Context, id types.UUID) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	err := h.store.DeleteTranslationById(c, repository.DeleteTranslationByIdParams{
		ID:       id,
		TenantID: tenantID.(string),
	})
	if err != nil {
		logger.Err(err).Msg("Error deleting translation")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.Status(http.StatusNoContent)
}

// GetTranslationByID implements core.ServerInterface.
func (h *TranslationHandler) GetTranslationByID(c *gin.Context, id types.UUID, params api.GetTranslationByIDParams) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	translation, err := h.store.GetTranslationById(c, repository.GetTranslationByIdParams{
		ID:       id,
		TenantID: tenantID.(string),
	})
	if err != nil {
		if err.Error() == pgx.ErrNoRows.Error() {
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, translation)
}

func (h *TranslationHandler) GetTranslation(c *gin.Context, params api.GetTranslationParams) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	translation, err := h.store.GetTranslation(c, repository.GetTranslationParams{
		TenantID:   tenantID.(string),
		EntityType: params.EntityType,
		EntityID:   params.EntityId,
		Field:      params.Field,
		Language:   string(params.Language),
	})
	if err != nil {
		// A missing translation is a normal 404 (the client probes every
		// field/language pair), not an error — don't pollute the logs with it.
		if err.Error() == pgx.ErrNoRows.Error() {
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		logger.Err(err).Msg("Error getting translation")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, translation)
}

// ListTranslations implements core.ServerInterface.
func (h *TranslationHandler) ListTranslations(c *gin.Context, params api.ListTranslationsParams) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	pagingRequest := helpers.PagingRequest{
		MaxPageSize:     50,
		DefaultPage:     1,
		DefaultPageSize: 10,
		DefaultSortBy:   "name",
		DefaultOrder:    "asc",
		Page:            params.Page,
		PageSize:        params.PageSize,
		SortBy:          params.SortBy,
		Order:           (*string)(params.Order),
	}

	pagingSql := helpers.GetPagingSQL(pagingRequest)

	like := pgtype.Text{
		Valid: false,
	}

	if params.Q != nil {
		like.String = *params.Q + "%"
		like.Valid = true
	}

	translations, err := h.store.ListTranslations(c, repository.ListTranslationsParams{
		TenantID: tenantID.(string),
		Like:     like,
		Limit:    pagingSql.PageSize,
		Offset:   pagingSql.Offset,
		SortBy:   pagingSql.SortBy,
		Order:    pagingSql.Order,
	})
	if err != nil {
		logger.Err(err).Msg("Error listing translations")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, translations)
}

// UpdateTranslation implements core.ServerInterface.
func (h *TranslationHandler) UpdateTranslation(c *gin.Context, id types.UUID) {
	if !auth.CanEditTenantSettings(c) {
		return
	}
	logger := util.GetLoggerFromCtx(c.Request.Context())
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}

	var request api.UpdateTranslationJSONRequestBody
	if err := c.ShouldBindJSON(&request); err != nil {
		logger.Err(err).Msg("Error binding JSON")
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}

	if helpers.AbortIfRefused(c, checkTranslationValue(request.Value)) {
		return
	}

	translation, err := h.store.UpdateTranslationById(c, repository.UpdateTranslationByIdParams{
		ID:       id,
		TenantID: tenantID.(string),
		Value:    request.Value,
	})
	if err != nil {
		logger.Err(err).Msg("Error updating translation")
		if err.Error() == pgx.ErrNoRows.Error() {
			c.JSON(http.StatusNotFound, helpers.ErrorResponse(err))
			return
		}
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.JSON(http.StatusOK, translation)
}

type TranslationHandler struct {
	store *db.Store
}

func NewTranslationHandler(store *db.Store) *TranslationHandler {
	handler := &TranslationHandler{store: store}
	return handler
}
