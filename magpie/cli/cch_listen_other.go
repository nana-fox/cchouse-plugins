//go:build !linux || !arm64

package cli

import (
	"errors"
	"net"
)

func cchChannel(bool) (net.Conn, error) { return nil, nil }

func cchSealListeners() error {
	return errors.New("cch-plugin requires Linux arm64")
}

func cchRoot(net.Conn) bool { return false }
