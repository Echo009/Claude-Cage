package reversesshfs

import (
	"fmt"
	"path"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func localProjectPath(directory string) bool {
	drive := filepath.VolumeName(directory)
	if len(drive) != 2 || drive[1] != ':' {
		return false
	}
	kind := windows.GetDriveType(windows.StringToUTF16Ptr(drive + "\\"))
	return kind == windows.DRIVE_FIXED || kind == windows.DRIVE_REMOVABLE
}

func handleID(fh windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(fh, &info); err != nil {
		return "", err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DEVICE) != 0 {
		return "", errDenied
	}
	id := fmt.Sprintf("%d/%d/%d", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow)
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return id, nil
	}
	if info.NumberOfLinks != 1 {
		return "", errDenied
	}
	return fmt.Sprintf("%s/%v/%d/%d", id, info.LastWriteTime, info.FileSizeHigh, info.FileSizeLow), nil
}

func (h *rootedHandlers) entryID(rel string) (string, error) {
	if rel == "." {
		return handleID(h.rootHandle)
	}
	fh, err := ntCreate(h.rootHandle, filepath.FromSlash(rel), windows.FILE_READ_ATTRIBUTES, 0, windows.FILE_OPEN, 0, windows.OBJ_DONT_REPARSE)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(fh)
	if err := h.checkHandle(fh); err != nil {
		return "", err
	}
	return handleID(fh)
}

func (h *rootedHandlers) entryVersion(rel string) string {
	parent, err := h.entryID(path.Dir(rel))
	if err != nil {
		return ""
	}
	if rel == "." {
		return entryVersion(rel, parent, parent)
	}
	entry, err := h.entryID(rel)
	if err != nil {
		return ""
	}
	return entryVersion(rel, parent, entry)
}

func (h *rootedHandlers) renameEntry(rel, name, expected string) error {
	return h.twoPaths(path.Join(h.rootPath, rel), path.Join(h.rootPath, path.Dir(rel), name), windows.DELETE|windows.FILE_READ_ATTRIBUTES, 0, true,
		func(src, parent windows.Handle, base string) error {
			parentID, err := handleID(parent)
			if err != nil {
				return err
			}
			id, err := handleID(src)
			if err != nil || entryVersion(rel, parentID, id) != expected {
				return errDenied
			}
			return renameHandle(src, parent, base, true)
		})
}
