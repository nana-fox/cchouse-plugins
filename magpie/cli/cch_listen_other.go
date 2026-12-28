//go:build !linux || !arm64

package cli

import "errors"

func cchSealListeners() error {
	return errors.New("cch-plugin requires Linux arm64")
}
