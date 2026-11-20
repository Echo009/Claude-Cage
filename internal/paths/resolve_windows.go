package paths

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

const (
	volumeNameDOS  = 0x0
	volumeNameNone = 0x4
)

type winPathOps struct {
	abs            func(string) (string, error)
	openHandle     func(string) (windows.Handle, error)
	closeHandle    func(windows.Handle) error
	finalPath      func(windows.Handle, uint32) (string, error)
	fileAttributes func(windows.Handle) (uint32, error)
	pathAttributes func(string) (uint32, error)
	queryDosDevice func(string) (string, error)
}

func defaultWinPathOps() winPathOps {
	return winPathOps{
		abs: filepath.Abs,
		openHandle: func(name string) (windows.Handle, error) {
			ptr, err := windows.UTF16PtrFromString(name)
			if err != nil {
				return windows.InvalidHandle, err
			}
			return windows.CreateFile(ptr, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		},
		closeHandle: windows.CloseHandle,
		finalPath: func(h windows.Handle, flags uint32) (string, error) {
			buf := make([]uint16, 512)
			for {
				n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), flags)
				if err != nil {
					return "", err
				}
				if n >= uint32(len(buf)) {
					buf = make([]uint16, n+1)
					continue
				}
				return windows.UTF16ToString(buf[:n]), nil
			}
		},
		fileAttributes: func(h windows.Handle) (uint32, error) {
			var info windows.ByHandleFileInformation
			if err := windows.GetFileInformationByHandle(h, &info); err != nil {
				return 0, err
			}
			return info.FileAttributes, nil
		},
		pathAttributes: func(name string) (uint32, error) {
			ptr, err := windows.UTF16PtrFromString(name)
			if err != nil {
				return 0, err
			}
			return windows.GetFileAttributes(ptr)
		},
		queryDosDevice: func(device string) (string, error) {
			ptr, err := windows.UTF16PtrFromString(device)
			if err != nil {
				return "", err
			}
			buf := make([]uint16, 512)
			for {
				n, err := windows.QueryDosDevice(ptr, &buf[0], uint32(len(buf)))
				if err != nil {
					if errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) && len(buf) < 32768 {
						buf = make([]uint16, len(buf)*2)
						continue
					}
					return "", err
				}
				return windows.UTF16ToString(buf[:n]), nil
			}
		},
	}
}

// Resolve follows directory junctions as well as symbolic links. EvalSymlinks
// may leave an NTFS mount-point reparse record in its original DOS spelling.
// Ask the kernel which object the open handle actually refers to instead, with
// a verified fallback for virtual/network drives (e.g. CBFS/SFTP mounts) where
// Mount Manager DOS resolution is unsupported.
func Resolve(path string) (string, error) {
	return resolveWindows(path, defaultWinPathOps(), 0)
}

func resolveWindows(path string, ops winPathOps, depth int) (string, error) {
	if depth > 4 {
		return "", &os.PathError{Op: "resolve", Path: path, Err: errors.ErrUnsupported}
	}
	abs, err := ops.abs(path)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	extended := extendedWinPath(abs)
	h, err := ops.openHandle(extended)
	if err != nil && extended != abs && shouldRetryPlainOpen(err) {
		if h2, err2 := ops.openHandle(abs); err2 == nil {
			h, err = h2, nil
		}
	}
	if err != nil {
		return "", &os.PathError{Op: "resolve", Path: path, Err: err}
	}
	defer ops.closeHandle(h)

	finalDOS, err := ops.finalPath(h, volumeNameDOS)
	if err == nil {
		cleaned := stripWinExtendedPrefix(finalDOS)
		if !strings.HasPrefix(cleaned, `\\?\`) {
			return cleaned, nil
		}
		if fb, fbErr := fallbackVirtualDrive(path, abs, h, ops, depth); fbErr == nil {
			return fb, nil
		}
		return cleaned, nil
	}
	if !isVirtualDriveFinalPathError(err) {
		return "", &os.PathError{Op: "resolve", Path: path, Err: err}
	}
	return fallbackVirtualDrive(path, abs, h, ops, depth)
}

func extendedWinPath(abs string) string {
	switch {
	case strings.HasPrefix(abs, `\\?\`), strings.HasPrefix(abs, `\\.\`):
		return abs
	case strings.HasPrefix(abs, `\\`):
		return `\\?\UNC\` + abs[2:]
	default:
		return `\\?\` + abs
	}
}

func stripWinExtendedPrefix(result string) string {
	if strings.HasPrefix(result, `\\?\UNC\`) {
		return `\\` + result[8:]
	}
	if strings.HasPrefix(result, `\\?\`) && len(result) >= 7 && result[5] == ':' {
		return result[4:]
	}
	return result
}

func isWindowsDrivePath(p string) bool {
	return len(p) >= 3 && p[1] == ':' && p[2] == '\\' && (('a' <= p[0] && p[0] <= 'z') || ('A' <= p[0] && p[0] <= 'Z'))
}

func shouldRetryPlainOpen(err error) bool {
	switch {
	case errors.Is(err, windows.ERROR_INVALID_NAME),
		errors.Is(err, windows.ERROR_INVALID_PARAMETER),
		errors.Is(err, windows.ERROR_NOT_SUPPORTED),
		errors.Is(err, windows.ERROR_INVALID_FUNCTION),
		errors.Is(err, windows.ERROR_BAD_NETPATH),
		errors.Is(err, windows.ERROR_BAD_NET_NAME),
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND),
		errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return true
	default:
		return false
	}
}

func isVirtualDriveFinalPathError(err error) bool {
	switch {
	case errors.Is(err, windows.ERROR_INVALID_FUNCTION),
		errors.Is(err, windows.ERROR_NOT_SUPPORTED),
		errors.Is(err, windows.ERROR_INVALID_PARAMETER),
		errors.Is(err, windows.ERROR_PATH_NOT_FOUND),
		errors.Is(err, windows.ERROR_FILE_NOT_FOUND),
		errors.Is(err, windows.ERROR_INVALID_NAME),
		errors.Is(err, windows.ERROR_BAD_NETPATH),
		errors.Is(err, windows.ERROR_BAD_NET_NAME),
		errors.Is(err, windows.ERROR_GEN_FAILURE),
		errors.Is(err, windows.ERROR_NO_MORE_FILES):
		return true
	default:
		return false
	}
}

func windowsAncestors(abs string) []string {
	var out []string
	for cur := abs; ; {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		out = append(out, cur)
		cur = parent
	}
	return out
}

func fallbackVirtualDrive(origPath, abs string, h windows.Handle, ops winPathOps, depth int) (string, error) {
	unsupported := func(cause error) (string, error) {
		// Do not wrap ERROR_PATH_NOT_FOUND/ERROR_FILE_NOT_FOUND via %w: the
		// handle is already open, so this is an unsupported filesystem, not a
		// missing path (os.IsNotExist must stay false).
		return "", &os.PathError{Op: "resolve", Path: origPath, Err: fmt.Errorf("%w (%v)", errors.ErrUnsupported, cause)}
	}
	attrs, err := ops.fileAttributes(h)
	if err != nil {
		return unsupported(err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return unsupported(errors.New("unresolvable reparse point"))
	}
	hasDrive := isWindowsDrivePath(abs)
	if hasDrive {
		drive := strings.ToUpper(abs[:1]) + ":"
		target, err := ops.queryDosDevice(drive)
		if err != nil {
			return unsupported(err)
		}
		// Resolve SUBST / local DOS aliases so they cannot bypass private-dir checks.
		if rest, ok := strings.CutPrefix(target, `\??\`); ok {
			var expanded string
			if unc, ok := strings.CutPrefix(rest, `UNC\`); ok {
				expanded = `\\` + unc + abs[2:]
			} else {
				expanded = rest + abs[2:]
			}
			return resolveWindows(expanded, ops, depth+1)
		}
	}
	for _, ancestor := range windowsAncestors(abs) {
		a, err := ops.pathAttributes(ancestor)
		if err != nil {
			return unsupported(err)
		}
		if a&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return unsupported(errors.New("unresolvable ancestor reparse point"))
		}
	}
	// reversesshfs/rooted_windows.go requires VOLUME_NAME_NONE support on the
	// directory handle for confined access; fail explicitly when unsupported.
	relName, err := ops.finalPath(h, volumeNameNone)
	if err != nil {
		return unsupported(err)
	}
	if hasDrive {
		drive := strings.ToUpper(abs[:1]) + ":"
		if strings.HasPrefix(relName, `\`) {
			candidate := filepath.Clean(drive + relName)
			if strings.EqualFold(candidate, abs) {
				return candidate, nil
			}
		}
		return drive + abs[2:], nil
	}
	return abs, nil
}
