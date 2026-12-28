package cli

import (
	"net"
	"os"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
)

func runCCHPlugin(args []string) error {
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
	if err := cchSealListeners(); err != nil {
		return err
	}
	directory := provider.StartCCHDirectory()
	gw := gateway.New()
	if channel != nil {
		go cchManage(channel, func(force bool) (any, string) { return directory.Snapshot(force) }, func(action string, fields map[string]string) (any, string) {
			return directory.Change(action, fields, gw.CCHCredentialChanged)
		})
	}
	return cchServer(gw.Handler()).Serve(l)
}
