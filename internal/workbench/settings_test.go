package workbench

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestWorkspaceResolveErrorDistinguishesDistinctFailures(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "unsupported-virtual-filesystem",
			err:  &os.PathError{Op: "resolve", Path: `Z:\proj`, Err: fmt.Errorf("%w (invalid function)", errors.ErrUnsupported)},
			want: "虚拟盘或网络挂载文件系统不支持安全的路径校验",
		},
		{
			name: "not-exist",
			err:  &os.PathError{Op: "resolve", Path: "/missing", Err: os.ErrNotExist},
			want: "项目目录不存在",
		},
		{
			name: "permission-denied",
			err:  &os.PathError{Op: "resolve", Path: "/secret", Err: os.ErrPermission},
			want: "没有权限访问该项目目录",
		},
		{
			name: "not-a-directory",
			err:  &os.PathError{Op: "resolve", Path: "/file/child", Err: syscall.ENOTDIR},
			want: "请选择一个项目文件夹",
		},
		{
			name: "other-io-error",
			err:  &os.PathError{Op: "resolve", Path: "/net/proj", Err: syscall.EIO},
			want: "磁盘或挂载驱动器已就绪",
		},
	}
	seen := map[string]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := workspaceResolveError(tc.err).Error()
			if !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, want substring %q", got, tc.want)
			}
			if prev, dup := seen[got]; dup {
				t.Fatalf("error %q collapsed with %q: %q", tc.name, prev, got)
			}
			seen[got] = tc.name
		})
	}
}

func TestValidateWorkspaceReportsDistinctPathErrors(t *testing.T) {
	s := testServer(t)
	base := t.TempDir()

	missing := filepath.Join(base, "does-not-exist")
	if _, err := validateWorkspace(missing, s.profile); err == nil || !strings.Contains(err.Error(), "项目目录不存在") {
		t.Fatalf("missing path error = %v", err)
	}

	regularFile := filepath.Join(base, "file.txt")
	if err := os.WriteFile(regularFile, []byte("hi"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := validateWorkspace(regularFile, s.profile); err == nil || !strings.Contains(err.Error(), "请选择一个项目文件夹") {
		t.Fatalf("regular file error = %v", err)
	}

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		lockedParent := filepath.Join(base, "locked")
		child := filepath.Join(lockedParent, "proj")
		if err := os.MkdirAll(child, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedParent, 0000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedParent, 0700) })
		if _, err := validateWorkspace(child, s.profile); err == nil || !strings.Contains(err.Error(), "没有权限访问") {
			t.Fatalf("permission error = %v", err)
		}
	}
}
