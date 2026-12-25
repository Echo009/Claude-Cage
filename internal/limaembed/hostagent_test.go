package limaembed

import (
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lima-vm/lima/v2/pkg/networks/usernet"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/desktopclient"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/netguard"
)

// The copy of limactl's hostagent command differs from it only as its
// header says: after a Lima upgrade, copy it again.
func TestHostagentCopy(t *testing.T) {
	upstream, err := os.ReadFile("../../third_party/lima/cmd/limactl/hostagent.go")
	if err != nil {
		t.Fatal(err)
	}
	ours, err := os.ReadFile("hostagent.go")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(string(upstream), "package main", "package limaembed", 1)
	want = strings.Replace(want, "WrapArgsError(cobra.ExactArgs(1))", "cobra.ExactArgs(1)", 1)
	want = strings.Replace(want, "signalCh := make(chan os.Signal, 1)", "signalCh := hostagentSignals", 1)
	want = strings.Replace(want, "signal.Notify(signalCh, os.Interrupt, syscall.SIGTERM)", "signal.Notify(signalCh, os.Interrupt, syscall.SIGTERM)\n\tstopNotification, err := watchHostagentStop(socket)\n\tif err != nil {\n\t\treturn err\n\t}\n\tdefer stopNotification()", 1)
	// Our header: the comment block after the license lines.
	got := string(ours)
	start := strings.Index(got, "// Copied from")
	end := strings.Index(got, "package limaembed")
	if start < 0 || end < start {
		t.Fatal("hostagent.go lost its header")
	}
	got = got[:start] + got[end:]
	if got != want {
		t.Error("hostagent.go differs from third_party/lima/cmd/limactl/hostagent.go beyond its header: copy it again")
	}
}

func TestHostagentMemoryFailureReachesStartupLog(t *testing.T) {
	profile := t.TempDir()
	var stderr strings.Builder
	log := hostagentDiagnostics(diagnostics.New(profile), &stderr)
	for _, line := range []string{
		`{"level":"info","msg":"starting QEMU"}`,
		`{"level":"debug","msg":"qemu[stderr]: WHPX: initializing partition"}`,
		`{"level":"debug","msg":"qemu[stderr]: qemu-system-x86_64: cannot set up guest memory 'pc.ram': token=private-token"}`,
	} {
		if _, err := log.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if got := stderr.String(); !strings.Contains(got, "qemu[stderr]: cannot set up guest memory") || strings.Count(got, "\n") != 1 || strings.Contains(got, "private-token") {
		t.Fatalf("incorrect startup log: %q", got)
	}
	events, err := os.ReadFile(filepath.Join(profile, "logs", "events.jsonl"))
	if err != nil || !strings.Contains(string(events), "WHPX: initializing partition") || strings.Contains(string(events), "private-token") {
		t.Fatalf("incorrect diagnostics: %s, %v", events, err)
	}
}

func TestInstallManagedGuestGateWiresNetstackAndProtectsControllerPort(t *testing.T) {
	savedOutbound, savedDial := usernet.Outbound, usernet.GuestDial
	t.Cleanup(func() {
		usernet.Outbound, usernet.GuestDial = savedOutbound, savedDial
	})

	profile, stateDir := t.TempDir(), t.TempDir()
	// Pre-seed a custom origin port outside 17777..17807 and verify ListenController
	// and installManagedGuestGate agree on the same recorded port.
	probeLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	customControlPort := probeLn.Addr().(*net.TCPAddr).Port
	probeLn.Close()
	if err := os.WriteFile(filepath.Join(profile, "control-port.json"), []byte(fmt.Sprintf(`{"port":%d}`, customControlPort)), 0600); err != nil {
		t.Fatal(err)
	}
	controllerLn, boundPort, err := desktopclient.ListenController(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer controllerLn.Close()

	serviceLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer serviceLn.Close()
	go func() {
		for {
			c, err := serviceLn.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("ok"))
			_ = c.Close()
		}
	}()
	servicePort := serviceLn.Addr().(*net.TCPAddr).Port

	networkFile := fmt.Sprintf("allow localhost:%d\nallow 127.0.0.1:%d\ndomain example.com\n", servicePort, boundPort)
	if err := os.WriteFile(filepath.Join(stateDir, netguard.FileName), []byte(networkFile), 0600); err != nil {
		t.Fatal(err)
	}
	policy, err := netguard.Load(stateDir)
	if err != nil {
		t.Fatal(err)
	}

	cfg := cage.DefaultConfig()
	gate, err := cage.NewEgressGate(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Close("test complete")

	installManagedGuestGate(profile, gate, policy)

	allowedDst := netip.MustParseAddrPort(fmt.Sprintf("127.0.0.1:%d", servicePort))
	controlDst := netip.MustParseAddrPort(fmt.Sprintf("127.0.0.1:%d", boundPort))
	if usernet.Outbound("tcp", allowedDst) {
		t.Fatal("managed VM allowed host loopback before safety report grant")
	}

	if err := gate.BeginCheck(); err != nil {
		t.Fatal(err)
	}
	status := gate.Status()
	report := cage.SafetyReport{
		Policy: cage.SafetyPolicyVersion, ID: "report-1", RunID: status.RunID,
		CheckID: status.CheckID, Configuration: status.Configuration, CreatedAt: time.Now(),
	}
	for _, id := range []string{"egress_policy", "proxy_transport", "dns_transport", "guest_settings", "browser_settings", "filesystem_boundary", "management_boundary", "fail_closed", "udp_policy", "ipv6_policy", "exit_consistency"} {
		report.Checks = append(report.Checks, cage.SafetyCheck{ID: id, Title: id, Critical: true, State: cage.CheckPassed, Evidence: "ok", CheckedAt: report.CreatedAt})
	}
	if err := gate.Grant(report); err != nil {
		t.Fatal(err)
	}

	if !usernet.Outbound("tcp", allowedDst) {
		t.Fatal("managed VM denied configured host loopback port after grant")
	}
	if usernet.Outbound("tcp", controlDst) {
		t.Fatalf("managed VM allowed recorded controller port %d", boundPort)
	}

	conn, err := usernet.GuestDial(t.Context(), "tcp", allowedDst.String())
	if err != nil {
		t.Fatalf("usernet.GuestDial failed: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	got, err := io.ReadAll(conn)
	if err != nil || string(got) != "ok" {
		t.Fatalf("read = %q, err = %v", got, err)
	}
}
