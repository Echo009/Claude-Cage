package paths

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func TestResolveWindowsVirtualDriveFallback(t *testing.T) {
	const fakeHandle = windows.Handle(0x1234)

	t.Run("raidrive-cbfs-plain-open-and-volume-name-none", func(t *testing.T) {
		ops := winPathOps{
			abs: func(p string) (string, error) { return p, nil },
			openHandle: func(name string) (windows.Handle, error) {
				if name == `\\?\z:\workspace\proj` {
					return windows.InvalidHandle, windows.ERROR_INVALID_NAME
				}
				if name == `z:\workspace\proj` {
					return fakeHandle, nil
				}
				return windows.InvalidHandle, windows.ERROR_PATH_NOT_FOUND
			},
			closeHandle: func(windows.Handle) error { return nil },
			finalPath: func(_ windows.Handle, flags uint32) (string, error) {
				if flags == volumeNameDOS {
					return "", windows.ERROR_INVALID_FUNCTION
				}
				return `\Workspace\Proj`, nil
			},
			fileAttributes: func(windows.Handle) (uint32, error) {
				return windows.FILE_ATTRIBUTE_DIRECTORY, nil
			},
			pathAttributes: func(string) (uint32, error) {
				return windows.FILE_ATTRIBUTE_DIRECTORY, nil
			},
			queryDosDevice: func(dev string) (string, error) {
				if dev != "Z:" {
					t.Fatalf("unexpected device %q", dev)
				}
				return `\Device\CBFS6\SFTP`, nil
			},
		}
		got, err := resolveWindows(`z:\workspace\proj`, ops, 0)
		if err != nil {
			t.Fatalf("expected virtual drive fallback to succeed, got %v", err)
		}
		if got != `Z:\Workspace\Proj` {
			t.Fatalf("got %q, want %q", got, `Z:\Workspace\Proj`)
		}
		if guest := Guest(Host(got)); guest != "/z/Workspace/Proj" {
			t.Fatalf("Guest(%q) = %q, want /z/Workspace/Proj", got, guest)
		}
	})

	t.Run("unsupported-virtual-drive-returns-err-unsupported-not-notexist", func(t *testing.T) {
		ops := winPathOps{
			abs:            func(p string) (string, error) { return p, nil },
			openHandle:     func(string) (windows.Handle, error) { return fakeHandle, nil },
			closeHandle:    func(windows.Handle) error { return nil },
			finalPath:      func(_ windows.Handle, flags uint32) (string, error) { return "", windows.ERROR_PATH_NOT_FOUND },
			fileAttributes: func(windows.Handle) (uint32, error) { return windows.FILE_ATTRIBUTE_DIRECTORY, nil },
			pathAttributes: func(string) (uint32, error) { return windows.FILE_ATTRIBUTE_DIRECTORY, nil },
			queryDosDevice: func(string) (string, error) { return `\Device\RaiDrive`, nil },
		}
		_, err := resolveWindows(`Z:\workspace\proj`, ops, 0)
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("expected errors.ErrUnsupported, got %v", err)
		}
		if os.IsNotExist(err) {
			t.Fatalf("unsupported filesystem error must not satisfy os.IsNotExist: %v", err)
		}
	})

	t.Run("reparse-point-on-virtual-drive-fails-closed", func(t *testing.T) {
		ops := winPathOps{
			abs:            func(p string) (string, error) { return p, nil },
			openHandle:     func(string) (windows.Handle, error) { return fakeHandle, nil },
			closeHandle:    func(windows.Handle) error { return nil },
			finalPath:      func(_ windows.Handle, flags uint32) (string, error) { return "", windows.ERROR_NOT_SUPPORTED },
			fileAttributes: func(windows.Handle) (uint32, error) { return windows.FILE_ATTRIBUTE_DIRECTORY, nil },
			pathAttributes: func(p string) (uint32, error) {
				if p == `Z:\workspace` {
					return windows.FILE_ATTRIBUTE_DIRECTORY | windows.FILE_ATTRIBUTE_REPARSE_POINT, nil
				}
				return windows.FILE_ATTRIBUTE_DIRECTORY, nil
			},
			queryDosDevice: func(string) (string, error) { return `\Device\CBFS6`, nil },
		}
		_, err := resolveWindows(`Z:\workspace\proj`, ops, 0)
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("ancestor reparse point was not rejected: %v", err)
		}
	})

	t.Run("subst-drive-expands-to-real-local-target", func(t *testing.T) {
		const realHandle = windows.Handle(0x5678)
		ops := winPathOps{
			abs: func(p string) (string, error) { return p, nil },
			openHandle: func(name string) (windows.Handle, error) {
				if name == `\\?\C:\Users\me\.claude-cage\sub` {
					return realHandle, nil
				}
				return fakeHandle, nil
			},
			closeHandle: func(windows.Handle) error { return nil },
			finalPath: func(h windows.Handle, flags uint32) (string, error) {
				if h == realHandle && flags == volumeNameDOS {
					return `\\?\C:\Users\me\.claude-cage\sub`, nil
				}
				return "", windows.ERROR_INVALID_FUNCTION
			},
			fileAttributes: func(windows.Handle) (uint32, error) { return windows.FILE_ATTRIBUTE_DIRECTORY, nil },
			pathAttributes: func(string) (uint32, error) { return windows.FILE_ATTRIBUTE_DIRECTORY, nil },
			queryDosDevice: func(dev string) (string, error) {
				if dev == "Z:" {
					return `\??\C:\Users\me\.claude-cage`, nil
				}
				return `\Device\HarddiskVolume3`, nil
			},
		}
		got, err := resolveWindows(`Z:\sub`, ops, 0)
		if err != nil {
			t.Fatalf("subst resolution failed: %v", err)
		}
		if got != `C:\Users\me\.claude-cage\sub` {
			t.Fatalf("subst target = %q, want C:\\Users\\me\\.claude-cage\\sub", got)
		}
	})

	t.Run("missing-path-preserves-notexist", func(t *testing.T) {
		ops := winPathOps{
			abs:        func(p string) (string, error) { return p, nil },
			openHandle: func(string) (windows.Handle, error) { return windows.InvalidHandle, windows.ERROR_FILE_NOT_FOUND },
		}
		_, err := resolveWindows(`C:\no-such-dir`, ops, 0)
		if !errors.Is(err, os.ErrNotExist) || errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("expected ErrNotExist, got %v", err)
		}
	})
}
