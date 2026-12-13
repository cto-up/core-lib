package core

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	api "github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

// maxPictureBytes caps one uploaded picture, a tenant's or a person's.
const maxPictureBytes = 5 << 20

// multipartSlack covers the multipart boundaries and part headers around the
// picture, so a picture just under the cap is not refused for its envelope.
const multipartSlack = 64 << 10

// tenantPicture names the stored object: its value is the file's base name,
// kept as it has always been so existing pictures keep loading.
type tenantPicture string

const (
	pictureLogo             tenantPicture = "logo"
	pictureBackground       tenantPicture = "bg"
	pictureBackgroundMobile tenantPicture = "bg-mobile"
)

func (p tenantPicture) path(tenantID string) string {
	return "/tenants/" + tenantID + "/core/pictures/" + string(p) + ".webp"
}

var (
	errPictureTooLarge = errors.New("the picture exceeds 5 MB")
	errNoTenant        = errors.New("the request names no tenant")
)

// badPictureError is an upload that holds no picture of an accepted type.
type badPictureError string

func (e badPictureError) Error() string { return string(e) }

// (POST /api/v1/tenant/pictures/logo)
func (s *TenantHandler) UploadTenantLogo(c *gin.Context) {
	s.storeTenantPicture(c, pictureLogo)
}

// (POST /api/v1/tenant/pictures/background)
func (s *TenantHandler) UploadTenantBackground(c *gin.Context) {
	s.storeTenantPicture(c, pictureBackground)
}

// (POST /api/v1/tenant/pictures/background-mobile)
func (s *TenantHandler) UploadTenantBackgroundMobile(c *gin.Context) {
	s.storeTenantPicture(c, pictureBackgroundMobile)
}

// (GET /public-api/v1/tenant/pictures/logo)
func (s *TenantHandler) GetTenantLogo(c *gin.Context, _ api.GetTenantLogoParams) {
	s.serveTenantPicture(c, pictureLogo)
}

// (GET /public-api/v1/tenant/pictures/background)
func (s *TenantHandler) GetTenantBackground(c *gin.Context, _ api.GetTenantBackgroundParams) {
	s.serveTenantPicture(c, pictureBackground)
}

// (GET /public-api/v1/tenant/pictures/background-mobile)
func (s *TenantHandler) GetTenantBackgroundMobile(c *gin.Context, _ api.GetTenantBackgroundMobileParams) {
	s.serveTenantPicture(c, pictureBackgroundMobile)
}

// serveTenantPicture leaves ETag, 304 and 404 to the file service; a request
// on a host with no tenant has no picture either.
func (s *TenantHandler) serveTenantPicture(c *gin.Context, p tenantPicture) {
	tenantID := c.GetString(auth.AUTH_TENANT_ID_KEY)
	if tenantID == "" {
		c.AbortWithStatusJSON(http.StatusNotFound, helpers.ErrorStringResponse(errNoTenant.Error()))
		return
	}
	_ = s.FileService.GetFile(c, p.path(tenantID))
}

func (s *TenantHandler) storeTenantPicture(c *gin.Context, p tenantPicture) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	if !auth.HasAdminPrivileges(c) {
		c.AbortWithStatusJSON(http.StatusForbidden, helpers.ErrorStringResponse(
			"only a tenant admin, a super admin or an acting reseller can change the tenant pictures"))
		return
	}
	tenantID := c.GetString(auth.AUTH_TENANT_ID_KEY)
	if tenantID == "" {
		c.AbortWithStatusJSON(http.StatusBadRequest, helpers.ErrorStringResponse(errNoTenant.Error()))
		return
	}

	data, err := readPictureField(c, "picture", "WebP")
	if err != nil {
		refusePicture(c, err)
		return
	}

	if err := s.FileService.SaveFile(c, data, p.path(tenantID)); err != nil {
		logger.Err(err).Str("picture", string(p)).Msg("storing the tenant picture failed")
		c.AbortWithStatusJSON(http.StatusInternalServerError, helpers.ErrorStringResponse("the picture could not be stored"))
		return
	}
	c.Status(http.StatusNoContent)
}

// refusePicture answers the error of readPictureField.
func refusePicture(c *gin.Context, err error) {
	var bad badPictureError
	switch {
	case errors.Is(err, errPictureTooLarge):
		c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{
			"code": inputlimit.CodeRequestTooLarge, "limit": maxPictureBytes, "message": err.Error(),
		})
	case errors.As(err, &bad):
		c.AbortWithStatusJSON(http.StatusBadRequest, helpers.ErrorStringResponse(err.Error()))
	default:
		logger := util.GetLoggerFromCtx(c.Request.Context())
		logger.Err(err).Msg("reading the uploaded picture failed")
		c.AbortWithStatusJSON(http.StatusInternalServerError, helpers.ErrorStringResponse("the picture could not be read"))
	}
}

var pictureTypes = map[string]string{"image/png": "PNG", "image/jpeg": "JPEG", "image/webp": "WebP"}

// readPictureField returns the bytes of the form's file once they are known to
// be a picture of an accepted type within maxPictureBytes. The body is capped
// before the form is parsed, so an oversized upload is cut off, not spooled.
func readPictureField(c *gin.Context, field string, accepted ...string) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPictureBytes+multipartSlack)
	header, err := c.FormFile(field)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, errPictureTooLarge
		}
		return nil, badPictureError(fmt.Sprintf("the form has no %q file", field))
	}
	if header.Size > maxPictureBytes {
		return nil, errPictureTooLarge
	}
	f, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(accepted, pictureTypes[http.DetectContentType(data)]) {
		return nil, badPictureError(fmt.Sprintf("only %s images are accepted", strings.Join(accepted, ", ")))
	}
	return data, nil
}
