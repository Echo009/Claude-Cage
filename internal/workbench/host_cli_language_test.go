package workbench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/uilocale"
)

func setHostCLILanguage(t *testing.T, s *Server, language string) {
	t.Helper()
	if err := writePrivate(filepath.Join(s.profile, uilocale.PreferenceFile), uilocale.Preference{Language: language}); err != nil {
		t.Fatal(err)
	}
}

func runHostCLIForTest(t *testing.T, s *Server, action string, args ...string) (int, string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	file := func(name string) *os.File {
		f, err := os.CreateTemp(t.TempDir(), name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	read := func(f *os.File) string {
		data, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	out, stderr := file("out"), file("err")
	code, err := HostCLI(ctx, s.configPath, action, args, file("in"), out, stderr)
	return code, read(out), read(stderr), err
}

func TestHostCLILanguageOnProxyFailure(t *testing.T) {
	s := agentTestController(t)
	setHostCLILanguage(t, s, "ru")
	if err := writePrivate(filepath.Join(s.profile, "initialization.json"), initializationRecord{Version: 1, Completed: true}); err != nil {
		t.Fatal(err)
	}
	s.deviceReset.startEnv = func(bool) error {
		now := time.Now()
		obs := networkObservation{Status: 503, Error: "proxy_unavailable", Reason: "node.handshake.timeout"}
		report := cage.SafetyReport{
			Policy: cage.SafetyPolicyVersion, ID: "report", RunID: "run", CheckID: "check", Configuration: "config", CreatedAt: now,
			Checks: []cage.SafetyCheck{{
				ID: "proxy_transport", Title: "终端检测通道", Critical: true, State: cage.CheckUnknown, CheckedAt: now,
				Evidence: terminalNetworkSample{guestObservation: guestObservation{Egress: obs}}.proxyFailureEvidence(),
				Remedy:   "在网络与代理设置中确认节点已应用并能连接；再重新检测",
			}},
		}
		return networkCheckError{report.Authorizes("run", "config", now)}
	}
	code, out, stderr, err := runHostCLIForTest(t, s, "run")
	if code != 1 || out != "" || err == nil {
		t.Fatalf("run returned %d, stdout=%q, err=%v", code, out, err)
	}
	if stderr != "Запуск среды Cage…\n" {
		t.Errorf("startup message: %q", stderr)
	}
	if strings.ContainsAny(err.Error(), "。；") || strings.ContainsFunc(err.Error(), func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		t.Errorf("untranslated failure: %s", err)
	}
	for _, want := range []string{"Проверка сети", "HTTP 503", "время ожидания", "прокси", "Доступ в интернет закрыт"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %q", want, err)
		}
	}
	if !strings.Contains(s.jobs.snapshot().Error, "联网检查未通过") {
		t.Error("CLI language changed the shared job")
	}
}

func TestHostCLILanguageFollowsProfile(t *testing.T) {
	s := agentTestController(t)
	s.instanceID = randomToken()
	s.account.lock()
	markTestVMRunning(t, s)
	for _, test := range []struct{ language, running, unlock string }{
		{"ru", "Среда Cage запущена", "Разблокируйте"},
		{"zh-CN", "Cage 环境正在运行", "解锁"},
	} {
		setHostCLILanguage(t, s, test.language)
		code, out, stderr, err := runHostCLIForTest(t, s, "status")
		if code != 0 || err != nil || stderr != "" || !strings.Contains(out, test.running) || !strings.Contains(out, test.unlock) {
			t.Fatalf("status (%s): %d %q %q %v", test.language, code, out, stderr, err)
		}
	}
}

func TestHostCLILanguageColdStartInPrivateDirectory(t *testing.T) {
	s := agentTestController(t)
	setHostCLILanguage(t, s, "ru")
	if err := writePrivate(filepath.Join(s.profile, "initialization.json"), initializationRecord{Version: 1, Completed: true}); err != nil {
		t.Fatal(err)
	}
	s.deviceReset.startEnv = func(bool) error {
		markTestVMRunning(t, s)
		s.mu.Lock()
		s.ready = true
		s.mu.Unlock()
		return nil
	}
	t.Chdir(s.profile)
	code, out, stderr, err := runHostCLIForTest(t, s, "run")
	if code != 1 || out != "" || !strings.HasPrefix(stderr, "Запуск среды Cage…\n") || err == nil {
		t.Fatalf("run: %d %q %q %v", code, out, stderr, err)
	}
	if !strings.Contains(err.Error(), "настройк") || !strings.Contains(err.Error(), "резервн") ||
		strings.ContainsFunc(stderr+err.Error(), func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		t.Fatalf("private directory: %q, %v", stderr, err)
	}
	if projects, err := s.projectPaths(); err != nil || len(projects) != 0 {
		t.Fatalf("rejected directory was shared: %v %v", projects, err)
	}
}

func TestHostCLILanguagePreservesAccountNames(t *testing.T) {
	s := agentTestController(t)
	setHostCLILanguage(t, s, "ru")
	account := claudeAccount{Number: 1, ID: strings.Repeat("a", 24), Name: "工作", Source: "managed", Email: "member@example.test", Status: "ready"}
	if err := s.saveClaudeAccounts(claudeAccountList{DefaultAccount: "auto", Accounts: []claudeAccount{account}}); err != nil {
		t.Fatal(err)
	}
	code, out, stderr, err := runHostCLIForTest(t, s, "account", "list")
	if code != 0 || err != nil || stderr != "" || !strings.Contains(out, "автоматический") || !strings.Contains(out, account.Name) {
		t.Fatalf("list: %d %q %q %v", code, out, stderr, err)
	}
	code, _, stderr, err = runHostCLIForTest(t, s, "account", "use", "#1")
	if code != 0 || err != nil || !strings.Contains(stderr, "сохран") {
		t.Fatalf("use: %d %q %v", code, stderr, err)
	}
}

func TestHostCLILanguageNetworkDetails(t *testing.T) {
	s := agentTestController(t)
	setHostCLILanguage(t, s, "ru")
	messages := hostCLIMessages(s.profile)
	for _, test := range []struct {
		status int
		reason string
		want   string
	}{
		{0, "", "Нет ответа"},
		{502, "untrusted", "HTTP 502"},
		{503, "node.connect.timeout", "ожидания подключения"},
		{503, "tls_handshake", "TLS"},
		{503, "proxy_resolve", "адрес узла"},
	} {
		var sample terminalNetworkSample
		sample.Egress = networkObservation{Status: test.status, Reason: test.reason}
		got := messages.evidence(sample.proxyFailureEvidence())
		if !strings.Contains(got, test.want) || strings.Contains(got, "untrusted") || strings.ContainsFunc(got, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			t.Errorf("proxy %d/%s: %q", test.status, test.reason, got)
		}
	}
	sample := terminalNetworkSample{proxyVerified: true}
	sample.DNS.Status = 504
	diagnostic := "联网检查未通过：DNS 与解析约束未能确认。" + sample.dnsFailureEvidence() + "。检查 DNS 配置、代理连通性与环境组件。外网保持关闭。"
	got := messages.networkError(diagnostic)
	if !strings.Contains(got, "внешний IP") || !strings.Contains(got, "DNS") || !strings.Contains(got, "HTTP 504") || !strings.Contains(got, "Доступ в интернет закрыт") {
		t.Errorf("DNS error: %q", got)
	}
	setHostCLILanguage(t, s, "zh-CN")
	if got := hostCLIMessages(s.profile).networkError(diagnostic); got != diagnostic {
		t.Errorf("original message changed: %q", got)
	}
}

func TestHostCLILanguageSafetyFailures(t *testing.T) {
	s := agentTestController(t)
	setHostCLILanguage(t, s, "ru")
	messages := hostCLIMessages(s.profile)
	now := time.Now()
	missing := incompleteExitSamples("", context.DeadlineExceeded,
		networkObservation{Status: 503, Reason: "node.handshake.timeout"}, nil,
		networkObservation{Status: 502, Reason: "unknown.reason"}, nil)
	evidence, remedy := filesystemBoundaryFailure(true, guestObservation{PrivateFile: "readable"}, "", "")
	dns, _ := dnsBypassIssue(guestObservation{})
	for _, tt := range []struct {
		id                      string
		state                   cage.CheckState
		title, evidence, remedy string
		want                    []string
	}{
		{"exit_consistency", cage.CheckUnknown, "出口符合已保存规则", missing,
			"选择非中国大陆出口，并核对静态 IP 或允许地区；静态 IP 和不限地区均须确认出口国家，已有基准不会随重检改变",
			[]string{"внешн", "хост", "терминал", "HTTP 503", "прокси", "браузер", "HTTP 502"}},
		{"filesystem_boundary", cage.CheckFailed, "共享文件与宿主私有目录", evidence, remedy, []string{"файл", "домашн"}},
		{"dns_transport", cage.CheckUnknown, "DNS 与解析约束", dns, "检查 DNS 配置、代理连通性与环境组件", []string{"UDP/53", "DNS"}},
		{"proxy_transport", cage.CheckUnknown, "终端检测通道", (&guestProbeError{kind: "transport"}).Error(), "", []string{"SSH", "255"}},
		{"egress_policy", cage.CheckUnknown, "环境外出站约束", (&guestProbeError{kind: "exit", exit: 42}).Error(), "", []string{"код", "42"}},
		{"ipv6_policy", cage.CheckUnknown, "IPv6 出站约束", "未能确认客机全局 IPv6 地址为零，或 IPv6 路由与拒绝证据不完整",
			"保持外网关闭。确认客机 IPv6 配置后重新检测", []string{"IPv6", "повторите"}},
		{"missing", "", "", "", "", []string{"запис", "повторите"}},
	} {
		t.Run(tt.id, func(t *testing.T) {
			report := cage.SafetyReport{
				Policy: cage.SafetyPolicyVersion, ID: "report", RunID: "run", CheckID: "check", Configuration: "config", CreatedAt: now,
			}
			if tt.id != "missing" {
				report.Checks = []cage.SafetyCheck{{
					ID: tt.id, Title: tt.title, Critical: true, State: tt.state,
					CheckedAt: now, Evidence: tt.evidence, Remedy: tt.remedy,
				}}
			}
			err := report.Authorizes("run", "config", now)
			if err == nil {
				t.Fatal("incomplete or failed report allowed access")
			}
			got := messages.networkError(err.Error())
			if strings.ContainsFunc(got, func(r rune) bool { return unicode.Is(unicode.Han, r) }) ||
				strings.Contains(got, "unknown.reason") || !strings.Contains(got, "Доступ в интернет закрыт") {
				t.Fatalf("diagnostic: %s", got)
			}
			for _, want := range tt.want {
				if !strings.Contains(strings.ToLower(got), strings.ToLower(want)) {
					t.Errorf("missing %q in %q", want, got)
				}
			}
		})
	}
}
