package gui

import (
	"bytes"
	"io"
	"net/http"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/settingsapi"
)

// CCHWeb serves the embedded browser page without launching a standalone
// gateway, updater, web server or desktop application.
func CCHWeb(gw *gateway.Server) http.Handler {
	page := Handler(webHost{quit: func() {}}, gw)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A channel change via the general preferences form also starts a
		// download. The form always sends the current channel, even for a
		// language change. Use the same merge rules as the upstream save.
		if r.Method == "POST" && r.URL.Path == "/api/settings" {
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				fail(w, err)
				return
			}
			cur, err := settings.LoadChecked()
			if err != nil {
				fail(w, err)
				return
			}
			if !cchSettingsAllowed(body, cur) {
				http.Error(w, "请在 cchouse 的扩展管理中更新 Magpie", http.StatusForbidden)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
		}
		page.ServeHTTP(w, r)
	})
}

func cchSettingsAllowed(body []byte, cur settings.Settings) bool {
	next, err := settingsapi.Merge(body, cur, true)
	// Leave malformed settings to the page's normal validation.
	return err != nil || next.UpdateChannel == cur.UpdateChannel
}
