package gui

import (
	"testing"

	"github.com/yetone/magpie/internal/settings"
)

func TestCCHSettingsChannel(t *testing.T) {
	cur := settings.Settings{UpdateChannel: settings.UpdateStable}
	if cchSettingsAllowed([]byte(`{"updateChannel":""}`), cur) ||
		!cchSettingsAllowed([]byte(`{"lang":"zh","updateChannel":"stable"}`), cur) ||
		!cchSettingsAllowed([]byte(`{"lang":"en"}`), cur) {
		t.Fatal("only channel changes must be refused")
	}
}
