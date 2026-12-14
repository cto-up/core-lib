package helpers

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/gin-gonic/gin"
)

// AbortIfRefused answers 422 when err is an input over its limit, or a text
// that cannot be stored, and says whether it did.
func AbortIfRefused(c *gin.Context, err error) bool {
	code := inputlimit.Code(err)
	if code == "" {
		return false
	}
	var long inputlimit.TextTooLongError
	var many inputlimit.TooManyItemsError
	var large inputlimit.TooLargeError
	var format inputlimit.InvalidFormatError
	switch {
	case errors.As(err, &long):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"code": code, "message": long.Error(), "field": long.Field, "size": long.Size, "limit": long.Limit,
		})
	case errors.As(err, &many):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"code": code, "message": many.Error(), "field": many.Field, "size": many.Size, "limit": many.Limit,
		})
	case errors.As(err, &large):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"code": code, "message": large.Error(), "field": large.Field, "size": large.Size, "limit": large.Limit,
		})
	case errors.As(err, &format):
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"code": code, "message": format.Error(), "field": format.Field,
		})
	default:
		c.AbortWithStatusJSON(http.StatusUnprocessableEntity, gin.H{
			"code": code, "message": inputlimit.ErrInvalidText.Error(),
		})
	}
	return true
}

// AbortIfBodyTooLarge answers 413 when err comes from an http.MaxBytesReader,
// and says whether it did.
func AbortIfBodyTooLarge(c *gin.Context, err error) bool {
	var tooLarge *http.MaxBytesError
	if !errors.As(err, &tooLarge) {
		return false
	}
	RefuseBody(c, tooLarge.Limit)
	return true
}

// RefuseBody answers 413 for a body over limit bytes.
func RefuseBody(c *gin.Context, limit int64) {
	c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{
		"code":    inputlimit.CodeRequestTooLarge,
		"limit":   limit,
		"message": fmt.Sprintf("This request is larger than %s. Nothing was saved. Send less at once.", byteSize(limit)),
	})
}

func byteSize(n int64) string {
	switch {
	case n >= 1<<20 && n%(1<<20) == 0:
		return fmt.Sprintf("%d MiB", n>>20)
	case n >= 1_000_000:
		return fmt.Sprintf("%d MB", n/1_000_000)
	case n%1024 == 0:
		return fmt.Sprintf("%d KiB", n>>10)
	default:
		return fmt.Sprintf("%d KB", n/1000)
	}
}
