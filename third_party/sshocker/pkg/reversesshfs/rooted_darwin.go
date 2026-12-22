package reversesshfs

import (
	"strings"

	"github.com/pkg/sftp"
	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

func statVFS(st *unix.Statfs_t) *sftp.StatVFS {
	return &sftp.StatVFS{
		Bsize:   uint64(st.Bsize),
		Frsize:  uint64(st.Bsize),
		Blocks:  st.Blocks,
		Bfree:   st.Bfree,
		Bavail:  st.Bavail,
		Files:   st.Files,
		Ffree:   st.Ffree,
		Favail:  st.Ffree,
		Flag:    uint64(st.Flags),
		Namemax: 255, // APFS and HFS+ names are at most 255 UTF-16 code units
	}
}

// renameNoReplace renames, failing with EEXIST when the new path exists, atomically.
func renameNoReplace(oldfd int, oldBase string, newfd int, newBase string) error {
	return unix.RenameatxNp(oldfd, oldBase, newfd, newBase, unix.RENAME_EXCL)
}

// fchmodatNoFollow never follows a symlink at base, and fails on one, as on Linux.
// If base is replaced by a symlink after the check, fchmodat changes the mode of the symlink itself.
func fchmodatNoFollow(dirfd int, base string, mode uint32) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, base, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return unix.ELOOP
	}
	return unix.Fchmodat(dirfd, base, mode, unix.AT_SYMLINK_NOFOLLOW)
}

// Open each component without following links and keep the client on the
// selected volume. Truncation is deferred until the descriptor is checked.
func cloudOpenat(fd int, name string, flags int, mode uint32) (int, error) {
	next, err := unix.Openat(fd, name, flags, mode)
	if err != nil {
		return -1, err
	}
	var parent, child unix.Stat_t
	if err = unix.Fstat(fd, &parent); err == nil {
		err = unix.Fstat(next, &child)
	}
	if err == nil && parent.Dev != child.Dev {
		err = unix.EXDEV
	}
	if err != nil {
		unix.Close(next)
		return -1, err
	}
	return next, nil
}

func (s rootedSys) rootAvailable() bool {
	var st unix.Statfs_t
	return unix.Fstatfs(s.rootFD, &st) == nil && st.Flags&unix.MNT_LOCAL != 0
}

func statEntry(fd int, base string, st *unix.Stat_t) error {
	return unix.Fstatat(fd, base, st, unix.AT_SYMLINK_NOFOLLOW)
}

// Do not stat an automount to discover what it points to. On Darwin, crossing
// a mount is normally detected only after openat, so also exclude nested
// remote mounts before inspecting any names below the export.
func localProjectPath(directory string) bool {
	n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil || n <= 0 {
		return false
	}
	mounts := make([]unix.Statfs_t, n+8)
	n, err = unix.Getfsstat(mounts, unix.MNT_NOWAIT)
	if err != nil || n <= 0 || n >= len(mounts) {
		return false
	}
	for _, m := range mounts[:n] {
		if m.Flags&unix.MNT_LOCAL != 0 && m.Flags&unix.MNT_AUTOMOUNTED == 0 && unix.ByteSliceToString(m.Fstypename[:]) != "autofs" {
			continue
		}
		if overlapsRemote(directory, unix.ByteSliceToString(m.Mntonname[:])) {
			return false
		}
	}
	return true
}

func overlapsRemote(directory, mount string) bool {
	normalize := func(s string) string {
		p := strings.ToLower(norm.NFD.String(s))
		// Firmlinks expose the data volume under both spellings.
		p = strings.TrimRight(p, "/") + "/"
		if rest, ok := strings.CutPrefix(p, "/system/volumes/data/"); ok {
			return "/" + rest
		}
		return p
	}
	d, m := normalize(directory), normalize(mount)
	return strings.HasPrefix(d, m) || strings.HasPrefix(m, d)
}
