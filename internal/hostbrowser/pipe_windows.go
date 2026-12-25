package hostbrowser

import (
	"encoding/binary"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Camoucat's Windows launcher calls _get_osfhandle(3) and (4) before
// forwarding the pipes to Firefox. Inheritable Win32 handles alone don't
// populate the C runtime's descriptor table. The CRT expects a packed count,
// one flag byte per descriptor, then the pointer-sized handle values.
func launcherDescriptors(null, read, write windows.Handle) []byte {
	const open, pipe, device = 0x01, 0x08, 0x40
	handles := [...]windows.Handle{null, null, null, read, write}
	table := binary.LittleEndian.AppendUint32(nil, uint32(len(handles)))
	table = append(table, open|device, open|device, open|device, open|pipe, open|pipe)
	for _, h := range handles {
		if unsafe.Sizeof(h) == 8 {
			table = binary.LittleEndian.AppendUint64(table, uint64(h))
		} else {
			table = binary.LittleEndian.AppendUint32(table, uint32(h))
		}
	}
	return table
}

func startWithPipes(cmd *exec.Cmd, read, write *os.File) error {
	app, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return err
	}
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(cmd.Args))
	if err != nil {
		return err
	}
	dir, err := windows.UTF16PtrFromString(cmd.Dir)
	if err != nil {
		return err
	}
	sort.Slice(cmd.Env, func(i, j int) bool { return strings.ToUpper(cmd.Env[i]) < strings.ToUpper(cmd.Env[j]) })
	var env []uint16
	for _, entry := range cmd.Env {
		value, err := windows.UTF16FromString(entry)
		if err != nil {
			return err
		}
		env = append(env, value...)
	}
	env = append(env, 0)

	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer null.Close()
	// Pass only these three handles, even when other environments launch
	// browsers at the same time. The client's ends of the pipes stay private.
	handles := [...]windows.Handle{windows.Handle(null.Fd()), windows.Handle(read.Fd()), windows.Handle(write.Fd())}
	for _, h := range handles {
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			return err
		}
		defer windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0)
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return err
	}
	defer attrs.Delete()
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&handles[0]), unsafe.Sizeof(handles)); err != nil {
		return err
	}

	var si windows.StartupInfoEx
	si.Cb = uint32(unsafe.Sizeof(si))
	si.ProcThreadAttributeList = attrs.List()
	si.Flags = windows.STARTF_USESTDHANDLES | windows.STARTF_USESHOWWINDOW
	si.ShowWindow = windows.SW_HIDE
	si.StdInput, si.StdOutput, si.StdErr = handles[0], handles[0], handles[0]
	table := launcherDescriptors(handles[0], handles[1], handles[2])
	// x/sys leaves STARTUPINFOW's two CRT fields after wShowWindow unnamed.
	type crtFields struct {
		showWindow, cbReserved2 uint16
		lpReserved2             *byte
	}
	crt := (*crtFields)(unsafe.Pointer(&si.ShowWindow))
	crt.cbReserved2 = uint16(len(table))
	crt.lpReserved2 = &table[0]

	var info windows.ProcessInformation
	err = windows.CreateProcess(app, line, nil, nil, true, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], dir, &si.StartupInfo, &info)
	runtime.KeepAlive(table)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(info.Thread)
	defer windows.CloseHandle(info.Process)
	cmd.Process, err = os.FindProcess(int(info.ProcessId))
	if err != nil {
		windows.TerminateProcess(info.Process, 1)
	}
	return err
}
