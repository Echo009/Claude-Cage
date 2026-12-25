package reversesshfs

import (
	"fmt"
	"os"
	"unsafe"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/windows"
)

// PROCESS_POWER_THROTTLING_STATE and its constants, which x/sys/windows lacks.
const (
	processPowerThrottling                = 4
	processPowerThrottlingCurrentVersion  = 1
	processPowerThrottlingExecutionSpeed  = 0x1
	processPowerThrottlingStateStructSize = unsafe.Sizeof(processPowerThrottlingState{})
)

type processPowerThrottlingState struct{ Version, ControlMask, StateMask uint32 }

var procSetProcessInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetProcessInformation")

// KeepFullSpeed opts the ssh process that carries a share out of execution speed
// throttling (EcoQoS). Windows 11 applies it to background processes without a
// window, whatever the power plan, and every byte of the share passes through ssh.
// The share works without it, so a failure is only logged.
func KeepFullSpeed(p *os.Process) {
	if err := keepFullSpeed(p); err != nil {
		logrus.WithError(err).Warnf("failed to opt ssh (pid %d) out of power throttling, shared files may be slow", p.Pid)
	}
}

func keepFullSpeed(p *os.Process) error {
	// p holds a handle of its own, so the PID cannot have been reused.
	h, err := windows.OpenProcess(windows.PROCESS_SET_INFORMATION, false, uint32(p.Pid))
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := procSetProcessInformation.Find(); err != nil {
		return err
	}
	// A set control bit with a clear state bit means: never throttle.
	state := processPowerThrottlingState{Version: processPowerThrottlingCurrentVersion, ControlMask: processPowerThrottlingExecutionSpeed}
	if ok, _, err := procSetProcessInformation.Call(uintptr(h), processPowerThrottling, uintptr(unsafe.Pointer(&state)), processPowerThrottlingStateStructSize); ok == 0 {
		return fmt.Errorf("SetProcessInformation: %w", err)
	}
	return nil
}
