package workbench

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"golang.org/x/sys/windows"
)

// conptyHost is one pseudoconsole implementation. Create, resize and close
// must all come from the same module: a handle from conpty.dll is not a
// kernel32 pseudoconsole.
type conptyHost struct {
	bundled bool
	create  func(size windows.Coord, in, out windows.Handle, flags uint32) (windows.Handle, error)
	resize  func(console windows.Handle, size windows.Coord) error
	close   func(console windows.Handle)
}

func inboxConPTYHost() conptyHost {
	return conptyHost{
		create: func(size windows.Coord, in, out windows.Handle, flags uint32) (windows.Handle, error) {
			var console windows.Handle
			err := windows.CreatePseudoConsole(size, in, out, flags, &console)
			return console, err
		},
		resize: windows.ResizePseudoConsole,
		close:  windows.ClosePseudoConsole,
	}
}

type conptyDLL struct {
	create, resize, close uintptr
}

func conptyHRESULT(name string, r0 uintptr) error {
	if r0 == 0 {
		return nil
	}
	return fmt.Errorf("%s failed: HRESULT 0x%08X", name, uint32(r0))
}

func packCoord(size windows.Coord) uint32 {
	return uint32(uint16(size.X)) | uint32(uint16(size.Y))<<16
}

func (d conptyDLL) host() conptyHost {
	return conptyHost{
		bundled: true,
		create: func(size windows.Coord, in, out windows.Handle, flags uint32) (windows.Handle, error) {
			var console windows.Handle
			r0, _, _ := syscall.SyscallN(d.create, uintptr(packCoord(size)), uintptr(in), uintptr(out), uintptr(flags), uintptr(unsafe.Pointer(&console)))
			if err := conptyHRESULT("CreatePseudoConsole", r0); err != nil {
				return 0, err
			}
			return console, nil
		},
		resize: func(console windows.Handle, size windows.Coord) error {
			r0, _, _ := syscall.SyscallN(d.resize, uintptr(console), uintptr(packCoord(size)))
			return conptyHRESULT("ResizePseudoConsole", r0)
		},
		close: func(console windows.Handle) {
			_, _, _ = syscall.SyscallN(d.close, uintptr(console))
		},
	}
}

func loadBundledConPTY(dir string) (conptyHost, error) {
	handle, err := windows.LoadLibraryEx(filepath.Join(dir, "conpty.dll"), 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return conptyHost{}, err
	}
	var loaded conptyDLL
	for _, proc := range []struct {
		name string
		slot *uintptr
	}{
		{"CreatePseudoConsole", &loaded.create},
		{"ResizePseudoConsole", &loaded.resize},
		{"ClosePseudoConsole", &loaded.close},
	} {
		addr, procErr := windows.GetProcAddress(handle, proc.name)
		if procErr != nil {
			_ = windows.FreeLibrary(handle)
			return conptyHost{}, procErr
		}
		*proc.slot = addr
	}
	// The module stays loaded for the process. Create, resize and close all
	// come from it, so freeing the library would invalidate those pointers.
	return loaded.host(), nil
}

func bundledConPTYDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "runtime", "conpty")
}

var conptyForTerminal = sync.OnceValues(func() (conptyHost, error) {
	host, err := terminalConPTYHost(windows.RtlGetVersion().BuildNumber, bundledConPTYDir())
	if err != nil {
		diagnostics.Log("error", "terminal", err.Error())
	}
	return host, err
})

func terminalConPTYHost(build uint32, dir string) (conptyHost, error) {
	kind, err := selectConPTYHost(build, conptyBundleReady(dir))
	if err != nil {
		return conptyHost{}, err
	}
	if kind == conptyHostInbox {
		return inboxConPTYHost(), nil
	}
	loaded, err := loadBundledConPTY(dir)
	if err == nil {
		return loaded, nil
	}
	// Apply the same policy to missing and unloadable bundles.
	if _, missingErr := selectConPTYHost(build, false); missingErr != nil {
		return conptyHost{}, fmt.Errorf("load runtime/conpty: %w", err)
	}
	diagnostics.Log("warn", "terminal", "bundled conpty failed to load, using the inbox host: "+err.Error())
	return inboxConPTYHost(), nil
}

// Select once, before creating a session. Never retry creation on a different
// host: resize and close must use the module that owns the console.
func openPseudoConsole(size windows.Coord, in, out windows.Handle) (windows.Handle, conptyHost, error) {
	host, err := conptyForTerminal()
	if err != nil {
		return 0, conptyHost{}, err
	}
	return host.open(size, in, out)
}

func (host conptyHost) open(size windows.Coord, in, out windows.Handle) (windows.Handle, conptyHost, error) {
	console, err := host.create(size, in, out, 0)
	if err != nil {
		if host.bundled {
			diagnostics.Log("error", "terminal", "bundled console host failed: "+err.Error())
		}
		return 0, conptyHost{}, err
	}
	return console, host, nil
}
