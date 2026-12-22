package reversesshfs

import "testing"

func TestProjectEntriesRequireLocalMounts(t *testing.T) {
	const mounts = `31 23 8:1 / / rw - ext4 /dev/test rw
32 31 0:1 / /home/auto rw - autofs systemd rw
33 31 0:3 / /media/remote\040folder rw - nfs4 example:/project rw
34 31 0:2 / /home/local rw - tmpfs tmpfs rw`
	for name, want := range map[string]bool{
		"/home/local/documents": true, "/home/autopsy": true,
		"/media/remote folder/sub": false, "/home/auto": false, "/home/auto/user": false,
	} {
		if localMounts(name, mounts) != want {
			t.Errorf("mounts for %q", name)
		}
	}
	for _, bad := range []string{"", "malformed", mounts + "\ntruncated", "32 31 0:1 / /home rw - tmpfs xyz rw"} {
		if localMounts("/home/user", bad) {
			t.Fatal("trusted incomplete mount information")
		}
	}
}
