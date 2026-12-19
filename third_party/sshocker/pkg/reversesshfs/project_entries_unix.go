//go:build linux || darwin

package reversesshfs

import (
	"fmt"
	"path"

	"golang.org/x/sys/unix"
)

func directoryID(st *unix.Stat_t) string {
	return fmt.Sprintf("%d/%d", st.Dev, st.Ino)
}

func entryIDs(fd int, base string) (string, string, error) {
	var parent, target unix.Stat_t
	if err := unix.Fstat(fd, &parent); err != nil {
		return "", "", err
	}
	if err := statEntry(fd, base, &target); err != nil {
		return "", "", err
	}
	if target.Dev != parent.Dev {
		return "", "", errDenied
	}
	switch target.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return directoryID(&parent), directoryID(&target), nil
	case unix.S_IFREG:
		if target.Nlink == 1 {
			return directoryID(&parent), fmt.Sprintf("%s/%v/%d", directoryID(&target), target.Ctim, target.Size), nil
		}
	}
	return "", "", errDenied
}

func (h *rootedHandlers) entryVersion(rel string) string {
	// Use the stricter no-cross-mount walk even for local projects.
	confined := rootedHandlers{rootedSys: h.rootedSys, cloud: true}
	fd, base, err := confined.openParent(rel)
	if err != nil {
		return ""
	}
	defer unix.Close(fd)
	parent, entry, err := entryIDs(fd, base)
	if err != nil {
		return ""
	}
	return entryVersion(rel, parent, entry)
}

func (h *rootedHandlers) renameEntry(rel, name, expected string) error {
	if _, err := h.writableRel(path.Join(h.rootPath, rel), true); err != nil {
		return err
	}
	if _, err := h.writableRel(path.Join(h.rootPath, path.Dir(rel), name), true); err != nil {
		return err
	}
	confined := rootedHandlers{rootedSys: h.rootedSys, cloud: true}
	fd, base, err := confined.openParent(rel)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	parent, entry, err := entryIDs(fd, base)
	if err != nil || entryVersion(rel, parent, entry) != expected {
		return errDenied
	}
	// No check-then-overwrite fallback on file systems without this flag.
	return renameNoReplace(fd, base, fd, name)
}
