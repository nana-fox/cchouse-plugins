package cli

import (
	"net"
	"os"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/gui"
	"github.com/yetone/magpie/internal/provider"
)

func runCCHPlugin(args []string) error {
	console := len(args) == 2 && args[1] == "--cch-console"
	if console {
		args = args[:1]
	}
	manage := len(args) == 1 && args[0] == "--cch-manage-v1"
	if manage {
		args = nil
	}
	path, err := cchSocket(args)
	if err != nil {
		return err
	}
	channel, err := cchChannel(manage)
	if err != nil {
		return err
	}
	if !console || channel == nil {
		if err := os.Unsetenv("CCH_CONSOLE"); err != nil {
			return err
		}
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
	directory := provider.StartCCHDirectory()
	gw := gateway.New()
	var page *gui.Web
	if console && channel != nil && os.Getenv("CCH_CONSOLE") == "1" {
		page, err = gui.StartWithGateway("127.0.0.1:0", gateway.Version, gw)
		if err != nil {
			return err
		}
	}
	if err := cchSealListeners(); err != nil {
		return err
	}
	if channel != nil {
		go cchManage(channel, func(action string) (any, string) {
			if action == "console" {
				if page == nil {
					return nil, "unavailable"
				}
				return page.Link, ""
			}
			return directory.Snapshot(action == "recheck")
		})
	}
	return cchServer(gw.Handler()).Serve(l)
}
