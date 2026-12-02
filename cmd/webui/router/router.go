// Package router registers the WebUI API and static frontend routes.
package router

import (
	"io/fs"
	"net/http"

	"github.com/ddy2006/packfs/cmd/webui/handler"
)

// New creates the HTTP handler for the API and, when assets is non-nil, the
// embedded frontend. The frontend uses hash routing, so no SPA fallback is
// needed for non-API paths.
func New(s *handler.Server, assets fs.FS) http.Handler {
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	if assets != nil {
		mux.Handle("GET /", http.FileServer(http.FS(assets)))
	}
	return mux
}
