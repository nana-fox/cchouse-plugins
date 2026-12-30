package gui

import (
	"net/http"

	"github.com/yetone/magpie/internal/gateway"
)

// CCHWeb serves the embedded browser page without launching a standalone
// gateway, updater, web server or desktop application.
func CCHWeb(gw *gateway.Server) http.Handler {
	return Handler(webHost{quit: func() {}}, gw)
}
