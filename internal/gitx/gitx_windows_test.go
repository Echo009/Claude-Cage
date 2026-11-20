//go:build windows

package gitx

import (
	"context"
	"testing"

	"golang.org/x/sys/windows"
)

func TestUntrustedCommandHidesWindow(t *testing.T) {
	cmd := Untrusted(context.Background(), "status")
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("expected hidden console attributes, got %+v", cmd.SysProcAttr)
	}
}
