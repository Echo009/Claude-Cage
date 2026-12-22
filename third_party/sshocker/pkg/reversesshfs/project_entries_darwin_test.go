package reversesshfs

import "testing"

func TestProjectEntriesExcludeRemoteMounts(t *testing.T) {
	for _, tc := range []struct {
		project, mount string
		overlap        bool
	}{
		{"/Users/local/Work", "/Users/local/Worker", false},
		{"/Users/local/Work", "/System/Volumes/Data/Users/local/work/remote", true},
		{"/Users/local/Work", "/Users/local", true},
		{"/Users/local/Work", "/users/local/work", true},
		{"/Volumes/café/Folder", "/volumes/cafe\u0301", true},
		{"/Volumes/Disk", "/Network/Servers", false},
	} {
		if overlapsRemote(tc.project, tc.mount) != tc.overlap {
			t.Fatalf("remote overlap: %+v", tc)
		}
	}
}
