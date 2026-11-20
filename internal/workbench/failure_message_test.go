package workbench

import (
	"errors"
	"strings"
	"testing"

	"github.com/sylvinus/agent-vm/internal/host"
)

func TestExecutionFailureNamesWindowsHypervisorPreflight(t *testing.T) {
	for _, line := range []string{host.HypervisorNotReady, host.HypervisorPlatformMissing} {
		output := "校验系统材料 696.8 / 696.8 MiB（100%）\nStarting agent-vm setup...\n" + line + "\n"
		message := executionFailure("准备 Ubuntu 22.04 镜像", errors.New("exit status 1"), output).Error()
		if !strings.Contains(message, "Windows 虚拟化尚未就绪") || !strings.Contains(message, "Windows Hypervisor Platform") || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesAPTResolverVariants(t *testing.T) {
	for _, line := range []string{
		"E: Failed to fetch http://deb.debian.org/debian/dists/trixie/InRelease  Something wicked happened resolving 'deb.debian.org:http' (-5 - No address associated with hostname)",
		"W: Unable to fetch: No address associated with hostname",
	} {
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), line).Error()
		if !strings.Contains(message, "域名解析失败") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesUnconfirmedStop(t *testing.T) {
	output := "Stopping VM 'claude-cage-downloads-1234'...\nError: VM 'claude-cage-downloads-1234' is still running, or Lima cannot say. See 'claude-cage list'.\n"
	message := executionFailure("停止环境", errors.New("exit status 1"), output).Error()
	if !strings.Contains(message, "无法确认环境已停止") || strings.Contains(message, "可识别") {
		t.Fatalf("%q", message)
	}
}

func TestExecutionFailureNamesMissingQEMU(t *testing.T) {
	for _, line := range []string{
		`level=fatal msg="exec: \"qemu-img\": executable file not found in %PATH%"`,
		"Error: Lima needs 'qemu-system-x86_64' on PATH (not found).",
	} {
		message := executionFailure("准备 Debian 13 镜像", errors.New("exit status 1"), line).Error()
		if !strings.Contains(message, "QEMU 组件") || !strings.Contains(message, "PATHEXT") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesCurlTLSEOF(t *testing.T) {
	for _, line := range []string{
		"正在验证 Anthropic 安装源…\ncurl: (35) TLS connect error: error:0A000126:SSL routines::unexpected eof while reading\n",
		"OpenSSL SSL_connect: SSL_ERROR_SYSCALL in connection to downloads.claude.ai:443",
	} {
		message := executionFailure("安装或更新环境软件", errors.New("exit status 35"), line).Error()
		if !strings.Contains(message, "TLS") || !strings.Contains(message, "TLS 1.2") || !strings.Contains(message, "不要关闭证书验证") || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
}

func TestExecutionFailureNamesInterruptedDpkgAndLock(t *testing.T) {
	for _, line := range []string{
		"E: dpkg was interrupted, you must manually run 'sudo dpkg --configure -a' to correct the problem.\n",
		"please run dpkg --configure -a to finish setup",
	} {
		message := executionFailure("启动环境", errors.New("exit status 1"), line).Error()
		if !strings.Contains(message, "被中断") || strings.Contains(message, "可识别") {
			t.Fatalf("%q -> %q", line, message)
		}
	}
	lockMsg := executionFailure("启动环境", errors.New("exit status 2"), "dpkg: error: dpkg frontend lock was locked by another process with pid 42").Error()
	if !strings.Contains(lockMsg, "另一个软件安装或更新进程") || strings.Contains(lockMsg, "可识别") {
		t.Fatalf("lock -> %q", lockMsg)
	}
}

func TestExecutionFailureNamesMountWhitespace(t *testing.T) {
	output := "Error: project path contains whitespace, which Lima cannot mount:\n  C:/Users/Jae Young/.claude-cage-downloads\nRename the directory, then retry.\n"
	message := executionFailure("启动环境", errors.New("exit status 1"), output).Error()
	if !strings.Contains(message, "包含空格") || strings.Contains(message, "可识别") {
		t.Fatalf("%q -> %q", output, message)
	}
}
