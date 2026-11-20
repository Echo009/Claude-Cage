//go:build windows

package managedproxy

import (
	"context"
	"testing"

	"golang.org/x/sys/windows"
)

func TestValidateCoreCommandHidesWindow(t *testing.T) {
	cmd := validateCoreCommand(context.Background(), `C:\Cage\mihomo.exe`, `C:\Cage\proxy`, `C:\Cage\proxy\validate.yaml`)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.HideWindow || cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("expected hidden console attributes, got %+v", cmd.SysProcAttr)
	}
}
