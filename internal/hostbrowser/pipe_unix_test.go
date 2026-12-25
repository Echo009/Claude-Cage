//go:build !windows

package hostbrowser

import "os"

func testBrowserPipes() (*os.File, *os.File) {
	return os.NewFile(3, "read"), os.NewFile(4, "write")
}
