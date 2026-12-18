package core

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/auth"
)

func pictureForm(field string, file []byte) (*bytes.Buffer, string) {
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	part, _ := mw.CreateFormFile(field, "me.png")
	_, _ = part.Write(file)
	_ = mw.Close()
	return &form, mw.FormDataContentType()
}

func TestUploadProfilePicture(t *testing.T) {
	sized := func(head string, size int) []byte { return append([]byte(head), make([]byte, size-len(head))...) }
	const png, jpeg = "\x89PNG\r\n\x1a\n", "\xff\xd8\xff\xe0"
	for _, tt := range []struct {
		name    string
		field   string
		file    []byte
		status  int
		message string
	}{
		{"PNG", "file", sized(png, 2048), http.StatusOK, ""},
		{"JPEG at the limit", "file", sized(jpeg, 5<<20), http.StatusOK, ""},
		{"WebP", "file", webpBytes(2048), http.StatusOK, ""},
		{"one byte over", "file", sized(png, 5<<20+1), http.StatusRequestEntityTooLarge, "the picture exceeds 5 MB"},
		{"far over", "file", sized(png, 9<<20), http.StatusRequestEntityTooLarge, "the picture exceeds 5 MB"},
		{"SVG", "file", []byte("<svg xmlns='http://www.w3.org/2000/svg'><script/></svg>"), http.StatusBadRequest, "only PNG, JPEG, WebP images are accepted"},
		{"any other bytes", "file", make([]byte, 2048), http.StatusBadRequest, "only PNG, JPEG, WebP images are accepted"},
		{"another field", "picture", sized(png, 2048), http.StatusBadRequest, `the form has no "file" file`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := &UserHandler{fileService: pictureHandler(t).FileService}
			form, contentType := pictureForm(tt.field, tt.file)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/me/profile/picture", form)
			c.Request.Header.Set("Content-Type", contentType)
			c.Set(auth.AUTH_USER_ID, "u1")
			h.UploadProfilePicture(c)
			c.Writer.WriteHeaderNow()

			require.Equal(t, tt.status, w.Code, w.Body.String())
			if tt.message != "" {
				require.Equal(t, tt.message, messageOf(t, w))
			}
			if tt.status == http.StatusRequestEntityTooLarge {
				var got struct {
					Code  string
					Limit int
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
				require.Equal(t, "request_too_large", got.Code)
				require.Equal(t, 5<<20, got.Limit)
			}
			stored, _ := h.fileService.FileExists(context.Background(), getProfilePictureFilePath("u1"))
			require.Equal(t, tt.status == http.StatusOK, stored)
		})
	}
}
