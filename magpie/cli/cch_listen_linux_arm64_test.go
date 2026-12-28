package cli

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestCCHListenerSeal(t *testing.T) {
	// The restriction cannot be undone. Apply it only in a fresh process.
	if os.Getenv("CCH_SEAL_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCCHListenerSeal$")
		cmd.Env = append(os.Environ(), "CCH_SEAL_CHILD=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
		return
	}
	if err := cchSealListeners(); err != nil {
		t.Fatal(err)
	}
	for range 8 {
		t.Run("listen", func(t *testing.T) {
			t.Parallel()
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if l != nil {
				l.Close()
			}
			if !errors.Is(err, syscall.EPERM) {
				t.Fatalf("listen returned %v", err)
			}
		})
	}
}
