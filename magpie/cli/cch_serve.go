package cli

import (
	"errors"
	"net"
	"net/http"
	"os"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/gui"
	"github.com/yetone/magpie/internal/provider"
)

func runCCHPlugin(args []string) error {
	manage, web, ok := cchOptions(args)
	if !ok {
		return errors.New("invalid cch-plugin options")
	}
	path, err := cchSocket(nil)
	if err != nil {
		return err
	}
	channel, err := cchChannel(manage)
	if err != nil {
		return err
	}
	if channel != nil {
		defer channel.Close()
	}
	// The launcher supplies a fresh private directory for every instance.
	// Never unlink a pre-existing file, even if it looks like a stale socket.
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	defer l.Close()
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	var view net.Listener
	if web {
		view = openWeb(path)
		if view != nil {
			defer view.Close()
		}
	}
	if err := cchSealListeners(); err != nil {
		return err
	}
	directory := provider.StartCCHDirectory()
	gw := gateway.New()
	if view != nil {
		gui.Version = gateway.Version
		go serveWeb(view, cchRoot, func() http.Handler {
			page := gui.CCHWeb(gw)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// This wrapper is reached only after webSession.authorize.
				if r.Method == http.MethodPost {
					session := r.Context().Value(sessionKey{}).(*webSession)
					ctx := r.Context()
					r = r.WithContext(provider.CCHWithConsole(ctx, func(save func() error) error {
						if err := ctx.Err(); err != nil {
							return err
						}
						return session.commit(save)
					}))
				}
				page.ServeHTTP(w, r)
			})
		})
	}
	if channel != nil {
		go cchManage(channel, func(force bool) (any, string) { return directory.Snapshot(force) })
	}
	return cchServer(gw.Handler()).Serve(l)
}
