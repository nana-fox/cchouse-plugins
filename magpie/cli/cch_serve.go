package cli

import (
	"net"
	"net/http"
	"os"
	"time"

	"github.com/yetone/magpie/internal/gateway"
)

func runCCHPlugin(args []string) error {
	path, err := cchSocket(args)
	if err != nil {
		return err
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
	if err := cchSealListeners(); err != nil {
		return err
	}
	srv := &http.Server{
		Handler:                      newCCHPluginHandler(gateway.New().Handler()),
		DisableGeneralOptionsHandler: true,
		MaxHeaderBytes:               16 << 10,
		ReadHeaderTimeout:            10 * time.Second,
		ReadTimeout:                  60 * time.Second,
		// No absolute write deadline on an SSE response.
	}
	srv.SetKeepAlivesEnabled(false)
	return srv.Serve(l)
}
