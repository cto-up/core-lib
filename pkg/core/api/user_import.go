package core

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/cto-up/core-lib/api/helpers"
	core "github.com/cto-up/core-lib/api/openapi/core"
	"github.com/cto-up/core-lib/pkg/shared/auth"
	"github.com/cto-up/core-lib/pkg/shared/event"
	"github.com/cto-up/core-lib/pkg/shared/inputlimit"
	"github.com/cto-up/core-lib/pkg/shared/util"
)

const (
	maxUserImportBytes = 1 << 20
	maxUserImportRows  = 1000
)

// importFile is a CSV of users, read whole before the first account is created.
type importFile struct {
	columns map[string]int
	rows    []importRow
}

type importRow struct {
	line   int
	record []string
	err    error
}

func (f importFile) value(row importRow, column string) string {
	return row.record[f.columns[column]]
}

type importError struct {
	Line  int    `json:"line"`
	Email string `json:"email"`
	Error string `json:"error"`
}

// importResult counts what the import did; its errors are told once, at the end.
type importResult struct {
	total, success, alreadyExists, failed int
	errors                                []importError
}

// readImportFile answers the request and returns false when the file is over a
// limit or is not a CSV of users.
func readImportFile(c *gin.Context) (importFile, bool) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUserImportBytes+multipartSlack)
	header, err := c.FormFile("file")
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		refuseImportSize(c, c.Request.ContentLength)
		return importFile{}, false
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(fmt.Errorf("file upload error: %v", err)))
		return importFile{}, false
	}
	if header.Size > maxUserImportBytes {
		refuseImportSize(c, header.Size)
		return importFile{}, false
	}
	src, err := header.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(fmt.Errorf("error opening file: %v", err)))
		return importFile{}, false
	}
	defer src.Close()

	file, err := parseImportFile(src)
	if helpers.AbortIfRefused(c, err) {
		return importFile{}, false
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return importFile{}, false
	}
	return file, true
}

func refuseImportSize(c *gin.Context, sent int64) {
	size := "too large"
	if sent > 0 {
		size = inputlimit.Thousands(int(sent)) + " bytes"
	}
	c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{
		"code":  inputlimit.CodeRequestTooLarge,
		"limit": maxUserImportBytes,
		"message": fmt.Sprintf("The file is %s; the limit is %s bytes. Nothing was imported. Split it into several files.",
			size, inputlimit.Thousands(maxUserImportBytes)),
	})
}

func parseImportFile(src io.Reader) (importFile, error) {
	reader := csv.NewReader(src)
	reader.Comma = ';'
	header, err := reader.Read()
	if err != nil {
		return importFile{}, fmt.Errorf("error reading CSV header: %v", err)
	}
	header[0] = util.StripBOM(header[0])

	file := importFile{columns: make(map[string]int, len(header))}
	for i, col := range header {
		file.columns[strings.ToLower(col)] = i
	}
	var missing []string
	for _, required := range []string{"lastname", "firstname", "email", "is_customer_admin"} {
		if _, ok := file.columns[required]; !ok {
			missing = append(missing, required)
		}
	}
	if len(missing) > 0 {
		return importFile{}, fmt.Errorf("invalid CSV format. Missing required columns: %v", missing)
	}

	for line := 2; ; line++ {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		file.rows = append(file.rows, importRow{line: line, record: record, err: err})
	}
	if n := len(file.rows); n > maxUserImportRows {
		return importFile{}, inputlimit.TooManyItemsError{
			Field: "rows", Size: n, Limit: maxUserImportRows, Advice: "Split it into several files.",
		}
	}
	return file, nil
}

// (POST /api/v1/users/import)
func (uh *UserAdminHandler) ImportUsersFromAdmin(c *gin.Context) {
	logger := util.GetLoggerFromCtx(c.Request.Context())
	subdomain, ok := requestSubdomain(c)
	if !ok {
		return
	}
	tenantID, exists := c.Get(auth.AUTH_TENANT_ID_KEY)
	if !exists {
		logger.Error().Msg("TenantID not found")
		c.JSON(http.StatusInternalServerError, helpers.ErrorStringResponse("TenantID not found"))
		return
	}
	file, ok := readImportFile(c)
	if !ok {
		return
	}
	baseAuthClient, err := uh.authProvider.GetAuthClientForSubdomain(c, subdomain)
	if err != nil {
		logger.Err(err).Msg("Failed to get auth client for subdomain")
		c.JSON(http.StatusInternalServerError, helpers.ErrorResponse(err))
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Transfer-Encoding", "chunked")

	ctx, stop := context.WithCancel(c.Request.Context())
	events := make(chan event.ProgressEvent)
	go func() {
		defer close(events)
		uh.importUsers(ctx, c, baseAuthClient, tenantID.(string), file, events)
	}()

	c.Stream(func(io.Writer) bool {
		select {
		case msg, ok := <-events:
			if !ok {
				return false
			}
			c.SSEvent("message", msg)
			return msg.Progress != 100
		case <-time.After(60 * time.Second):
			c.SSEvent("message", event.NewProgressEvent("ERROR", "Generation timeout", 100))
			return false
		}
	})
	// The caller is served or gone: the import ends at the row it is on. It uses
	// the gin context, so the handler waits for it.
	stop()
	for range events {
	}
}

// importUsers creates one account per row until ctx ends, which it checks
// between two rows so that no account is left half made.
func (uh *UserAdminHandler) importUsers(ctx context.Context, c *gin.Context, client auth.AuthClient, tenantID string, file importFile, events chan<- event.ProgressEvent) {
	send := func(message string, progress int) bool {
		select {
		case events <- event.NewProgressEvent("INFO", message, progress):
			return true
		case <-ctx.Done():
			return false
		}
	}
	var r importResult
	for _, row := range file.rows {
		if !send(fmt.Sprintf(`Processing 
			line: %d,
			success: %d,
			already exists: %d,
			failed: %d`, row.line, r.success, r.alreadyExists, r.failed), 50) || ctx.Err() != nil {
			return
		}
		uh.importUser(c, client, tenantID, file, row, &r)
	}
	send(fmt.Sprintf(`Finished processing Users. Results:
			total: %d,
			success: %d,
			already exists: %d,
			failed: %d,
			errors: %v`,
		r.total, r.success, r.alreadyExists, r.failed, r.errors), 100)
}

func (uh *UserAdminHandler) importUser(c *gin.Context, client auth.AuthClient, tenantID string, file importFile, row importRow, r *importResult) {
	if row.err != nil {
		r.errors = append(r.errors, importError{Line: row.line, Error: fmt.Sprintf("error reading line: %v", row.err)})
		r.failed++
		return
	}
	r.total++

	email := file.value(row, "email")
	fail := func(reason string) {
		r.errors = append(r.errors, importError{Line: row.line, Email: email, Error: reason})
	}
	if !auth.HasAdminPrivileges(c) {
		fail("must be an RESELLER, CUSTOMER_ADMIN or SUPER_ADMIN to assign CUSTOMER_ADMIN role to a user.")
		r.failed++
		return
	}
	req := core.NewUser{
		Email: email,
		Name:  file.value(row, "firstname") + " " + file.value(row, "lastname"),
		Roles: []core.Role{},
	}
	if parseBoolFlag(file.value(row, "is_customer_admin")) {
		req.Roles = []core.Role{core.CUSTOMERADMIN}
	}
	silent := false
	if _, ok := file.columns["silent"]; ok {
		silent = parseBoolFlag(file.value(row, "silent"))
	}
	if silent {
		req.Silent = &silent
	}

	logger := util.GetLoggerFromCtx(c.Request.Context())
	if err := auth.MayInvite(c, tenantID, req.Email); err != nil {
		fail(err.Error())
		r.failed++
		return
	}
	if _, err := uh.userService.CreateUser(c, client, tenantID, req, nil); err != nil {
		logger.Err(err).Msg("Failed to create user")
		if auth.IsEmailAlreadyExists(err) {
			fail("email already exists")
			r.alreadyExists++
			return
		}
		fail(fmt.Sprintf("error creating user: %v", err))
		r.failed++
		return
	}
	if !silent {
		url, err := getWelcomeEmailURL(c)
		if err != nil {
			fail(fmt.Sprintf("error getting welcome email url: %v", err))
			r.failed++
			return
		}
		if err := sendWelcomeEmail(c, client, url, req.Email); err != nil {
			fail(fmt.Sprintf("added, but no email went out: %v", err))
		}
	}
	r.success++
}

// parseBoolFlag converts a CSV cell to a boolean. Accepts y/yes/true/1
// (case-insensitive, surrounding whitespace tolerated). Anything else,
// including empty, is false.
func parseBoolFlag(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "y", "yes", "true", "1":
		return true
	}
	return false
}
