package core

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/cto-up/core-lib/api/helpers"
	coreapi "github.com/cto-up/core-lib/pkg/core/api"
	"github.com/gin-gonic/gin"
)

const (
	coreBodyLimit = 1 << 20
	// A workflow graph, a workflow bundle or an operation import can be large.
	libraryBodyLimit = 16 << 20
	// uploadEnvelope is what a form adds around its file.
	uploadEnvelope = 64 << 10

	coreModule   = "github.com/cto-up/core-lib"
	publicPrefix = "/public-api/"
)

// BodyLimits is the largest request body, in bytes, each route of an app reads
// (office#806). A route named in Routes or Uploads has that limit; any other
// has 1 MiB when it is core-lib's, Public under /public-api/, 16 MiB when it is
// another library's, and Default when it is the app's own.
//
// A route is named as gin registers it: "POST /api/v1/items/:id/attachments".
type BodyLimits struct {
	// Default is for the app's own routes. Required.
	Default int64
	// Public is for the routes under /public-api/; 0 means Default.
	Public int64
	// Routes are the routes with a limit of their own.
	Routes map[string]int64
	// Uploads are the routes that take a file, with its largest size; the form
	// around it comes on top. Their body reaches the handler as it arrives,
	// where any other body of undeclared length is first read whole.
	Uploads map[string]int64
}

// bodyLimiter answers 413 before a handler reads a body over its route's limit.
// It never looks at the content type: gin's JSON binding ignores it, so an
// exemption for forms would be bypassed with one header.
type bodyLimiter struct {
	BodyLimits
	coreUploads map[string]bool
	// appModule tells the app's own routes from a library's.
	appModule string
}

func newBodyLimiter(limits BodyLimits) (*bodyLimiter, error) {
	if limits.Default <= 0 {
		return nil, errors.New("BodyLimits.Default is required")
	}
	if limits.Public == 0 {
		limits.Public = limits.Default
	}
	// Copies: LimitBody and LimitUpload add to them.
	limits.Routes, limits.Uploads = cloned(limits.Routes), cloned(limits.Uploads)
	l := &bodyLimiter{BodyLimits: limits, coreUploads: coreapi.UploadRoutes()}
	if info, ok := debug.ReadBuildInfo(); ok {
		l.appModule = info.Main.Path
	}
	return l, nil
}

func cloned(m map[string]int64) map[string]int64 {
	if m == nil {
		return map[string]int64{}
	}
	return maps.Clone(m)
}

// limitOf takes the name of the route's handler, which holds the package it
// comes from. A handler the app wraps in a function of its own is the app's.
func (l *bodyLimiter) limitOf(method, path, handler string) int64 {
	if limit, ok := l.Routes[method+" "+path]; ok {
		return limit
	}
	switch {
	case strings.HasPrefix(handler, coreModule+"/"):
		return coreBodyLimit
	case strings.HasPrefix(path, publicPrefix):
		return l.Public
	case l.appModule == "",
		strings.HasPrefix(handler, "main."), strings.HasPrefix(handler, l.appModule+"/"):
		return l.Default
	}
	return libraryBodyLimit
}

func (l *bodyLimiter) handle(c *gin.Context) {
	// A websocket and most GETs carry no body.
	if c.Request.Body == nil || c.Request.Body == http.NoBody {
		return
	}
	route := c.Request.Method + " " + c.FullPath()
	if l.coreUploads[route] {
		return
	}
	limit, upload := l.Uploads[route]
	cut := limit + uploadEnvelope
	if !upload {
		limit = l.limitOf(c.Request.Method, c.FullPath(), c.HandlerName())
		cut = limit
	}
	if c.Request.ContentLength > cut {
		helpers.RefuseBody(c, limit)
		return
	}
	if c.Request.ContentLength >= 0 {
		return
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, cut)
	if upload {
		c.Request.Body = body
		return
	}
	raw, err := io.ReadAll(body)
	if helpers.AbortIfBodyTooLarge(c, err) {
		return
	}
	if err != nil {
		c.AbortWithStatusJSON(http.StatusBadRequest, helpers.ErrorResponse(err))
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(raw))
}

// check names every listed route the router does not have.
func (l *bodyLimiter) check(routes gin.RoutesInfo) error {
	known := make(map[string]bool, len(routes))
	for _, r := range routes {
		known[r.Method+" "+r.Path] = true
	}
	var unknown []string
	for _, listed := range []map[string]int64{l.Routes, l.Uploads} {
		for route := range listed {
			if !known[route] {
				unknown = append(unknown, route)
			}
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return fmt.Errorf("BodyLimits names routes that do not exist: %s", strings.Join(unknown, ", "))
}

// LimitBody gives one route its limit, as BodyLimits.Routes does. It is for a
// route that is only mounted when a feature is on: call it where the route is
// registered, before serving.
func (sc *ServerConfig) LimitBody(route string, limit int64) { sc.bodyLimits.Routes[route] = limit }

// LimitUpload is LimitBody for a route that takes a file, as BodyLimits.Uploads.
func (sc *ServerConfig) LimitUpload(route string, limit int64) { sc.bodyLimits.Uploads[route] = limit }

// CheckBodyLimits fails when BodyLimits names a route that does not exist. An
// app calls it once every route is registered, and refuses to start on an error.
func (sc *ServerConfig) CheckBodyLimits() error {
	return sc.bodyLimits.check(sc.Router.Routes())
}
