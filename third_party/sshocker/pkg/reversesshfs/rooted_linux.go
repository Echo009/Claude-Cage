package reversesshfs

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/sftp"
	"golang.org/x/sys/unix"
)

func statVFS(st *unix.Statfs_t) *sftp.StatVFS {
	return &sftp.StatVFS{
		Bsize:   uint64(st.Bsize),
		Frsize:  uint64(st.Frsize),
		Blocks:  st.Blocks,
		Bfree:   st.Bfree,
		Bavail:  st.Bavail,
		Files:   st.Files,
		Ffree:   st.Ffree,
		Favail:  st.Ffree,
		Flag:    uint64(st.Flags),
		Namemax: uint64(st.Namelen),
	}
}

// renameNoReplace renames, failing with EEXIST when the new path exists, atomically.
func renameNoReplace(oldfd int, oldBase string, newfd int, newBase string) error {
	return unix.Renameat2(oldfd, oldBase, newfd, newBase, unix.RENAME_NOREPLACE)
}

// fchmodatNoFollow never follows a symlink at base, and fails on one.
// Only fchmodat2 (kernel 6.6+) supports AT_SYMLINK_NOFOLLOW, and it fails with EOPNOTSUPP on a symlink.
func fchmodatNoFollow(dirfd int, base string, mode uint32) error {
	err := unix.Fchmodat(dirfd, base, mode, unix.AT_SYMLINK_NOFOLLOW)
	if !errors.Is(err, unix.EOPNOTSUPP) && !errors.Is(err, unix.ENOSYS) {
		return err
	}
	return fchmodatOPath(dirfd, base, mode)
}

// fchmodatOPath is the fallback of fchmodatNoFollow, as in glibc:
// fchmod does not work on an O_PATH fd, but chmod on its /proc/self/fd entry does,
// and unlike opening base for reading, needs no read permission.
func fchmodatOPath(dirfd int, base string, mode uint32) error {
	fd, err := unix.Openat(dirfd, base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return unix.ELOOP
	}
	return unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
}

// NO_XDEV also catches a bind mount pointing outside the authorized directory
// on the same filesystem. Kernels without openat2 fail closed.
func cloudOpenat(fd int, name string, flags int, mode uint32) (int, error) {
	if flags&unix.O_CREAT == 0 {
		mode = 0
	}
	return unix.Openat2(fd, name, &unix.OpenHow{Flags: uint64(flags), Mode: uint64(mode), Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_BENEATH})
}

func (s rootedSys) rootAvailable() bool {
	var st unix.Statfs_t
	if unix.Fstatfs(s.rootFD, &st) != nil {
		return false
	}
	switch uint32(st.Type) {
	case unix.EXT4_SUPER_MAGIC, unix.XFS_SUPER_MAGIC, unix.BTRFS_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.OVERLAYFS_SUPER_MAGIC, unix.F2FS_SUPER_MAGIC:
		return true
	}
	return false
}

func statEntry(fd int, base string, st *unix.Stat_t) error {
	f, err := cloudOpenat(fd, base, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(f)
	return unix.Fstat(f, st)
}

// Read the kernel's mount table without resolving the path. Nested mounts
// inside a project are independently excluded by RESOLVE_NO_XDEV.
func localProjectPath(directory string) bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	return err == nil && localMounts(directory, string(data))
}

func localMounts(directory, table string) bool {
	found := false
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	for line := range strings.SplitSeq(strings.TrimSpace(table), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, kind := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(kind) < 1 {
			return false
		}
		mount := unescape.Replace(fields[4])
		if mount != "/" && directory != mount && !strings.HasPrefix(directory, mount+"/") {
			continue
		}
		found = found || mount == "/"
		switch kind[0] {
		case "rootfs": // kernel's initial RAM filesystem
			if mount != "/" {
				return false
			}
		case "ext2", "ext3", "ext4", "xfs", "btrfs", "tmpfs", "overlay", "f2fs":
		default:
			return false
		}
	}
	return found
}
