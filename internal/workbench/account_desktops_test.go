package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDesktopCatalogUsesStableNumbersWithoutStartingGuest(t *testing.T) {
	s := testServer(t)
	accounts := []claudeAccount{{ID: strings.Repeat("a", 24), Label: "工作", Number: 9}, {ID: strings.Repeat("b", 24), Label: "个人", Number: 3}}
	if err := s.saveClaudeAccounts(claudeAccountList{Accounts: accounts}); err != nil {
		t.Fatal(err)
	}
	var view struct {
		Supported bool
		Accounts  []desktopEntry
	}
	resp := request(s, "GET", "/api/desktop-instances", s.origin, "", true)
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &view) != nil || !view.Supported || len(view.Accounts) != 2 {
		t.Fatalf("catalog: %d %s", resp.Code, resp.Body.String())
	}
	if a := view.Accounts[0]; a.Number != 9 || a.ID != accounts[0].ID || a.Running {
		t.Fatalf("incorrect account state: %+v", a)
	}
	if a := view.Accounts[1]; a.Number != 3 {
		t.Fatalf("second entry: %+v", a)
	}
}

func TestDesktopInstanceNeverFallsBackToNativeDefault(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("a", 24)
	if w := request(s, "POST", "/api/desktop-instances/"+id+"/start", "https://claude.ai", "{}", true); w.Code != 403 {
		t.Fatalf("cross-origin start: %d", w.Code)
	}
	if w := request(s, "POST", "/api/desktop-instances/default/start", s.origin, "{}", true); w.Code != 404 {
		t.Fatalf("invalid instance: %d", w.Code)
	}
	if w := request(s, "POST", "/api/desktop-instances/"+id+"/stop", s.origin, "{}", false); w.Code != 401 {
		t.Fatalf("unauthenticated stop: %d", w.Code)
	}
}

func TestClaudeAccountsLoadPreservesDataAndDropsLegacyPerAccountExit(t *testing.T) {
	s := testServer(t)
	id := strings.Repeat("a", 24)
	raw := `{
		"pending_proxy_node": "` + strings.Repeat("b", 24) + `",
		"accounts": [{
			"id": "` + id + `",
			"number": 2,
			"label": "主力账号",
			"source": "managed",
			"status": "changed",
			"code_unlinked": true,
			"desktop_instance_id": "default",
			"desktop_status": "ready",
			"email": "user@example.org",
			"organization": "4e3afbdf-2c9d-42ca-b87d-ebced8fcc539",
			"proxy_node_id": "` + strings.Repeat("c", 24) + `",
			"desktop_dedicated_network": true,
			"usage_status": "identity_changed"
		}]
	}`
	if err := os.WriteFile(filepath.Join(s.profile, "claude-accounts.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	list, err := s.loadClaudeAccounts()
	if err != nil {
		t.Fatalf("legacy config failed to load: %v", err)
	}
	if len(list.Accounts) != 1 {
		t.Fatalf("unexpected account count: %+v", list)
	}
	a := list.Accounts[0]
	if a.ID != id || a.Label != "主力账号" || a.Email != "user@example.org" || a.DesktopInstanceID != "default" || a.DesktopStatus != "ready" {
		t.Fatalf("account fields lost during migration: %+v", a)
	}
	if a.Status != "signed_out" || a.UsageStatus != "signed_out" {
		t.Fatalf("unlinked changed account was not healed: %+v", a)
	}
	if err := s.saveClaudeAccounts(list); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(s.profile, "claude-accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"proxy_node_id", "desktop_dedicated_network", "pending_proxy_node"} {
		if strings.Contains(string(saved), legacy) {
			t.Fatalf("legacy field %q remained after save: %s", legacy, saved)
		}
	}
}

func TestDesktopMetadataRenameHTTP(t *testing.T) {
	s := testServer(t)
	accountID := strings.Repeat("a", 24)
	instanceID := strings.Repeat("b", 24)
	pendingID := strings.Repeat("c", 24)
	if err := s.saveClaudeAccounts(claudeAccountList{
		Accounts:       []claudeAccount{{ID: accountID, Label: "工作", Number: 2, DesktopInstanceID: instanceID}},
		PendingDesktop: pendingID,
	}); err != nil {
		t.Fatal(err)
	}
	if w := request(s, "POST", "/api/desktop-instances/"+instanceID+"/metadata", "https://claude.ai", `{"label":"研发"}`, true); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin rename: %d", w.Code)
	}
	if w := request(s, "POST", "/api/desktop-instances/"+instanceID+"/metadata", s.origin, `{"label":"研发"}`, false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated rename: %d", w.Code)
	}
	if w := request(s, "POST", "/api/desktop-instances/"+instanceID+"/metadata", s.origin, `{"label":"   "}`, true); w.Code != http.StatusBadRequest {
		t.Fatalf("blank rename: %d", w.Code)
	}
	if w := request(s, "POST", "/api/desktop-instances/"+strings.Repeat("f", 24)+"/metadata", s.origin, `{"label":"不存在"}`, true); w.Code != http.StatusNotFound {
		t.Fatalf("missing instance rename: %d", w.Code)
	}
	var updated desktopEntry
	if w := request(s, "POST", "/api/desktop-instances/"+instanceID+"/metadata", s.origin, `{"label":" 研发专用桌面 "}`, true); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &updated) != nil || updated.Label != "研发专用桌面" || updated.Number != 2 {
		t.Fatalf("rename bound desktop: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, "POST", "/api/desktop-instances/default/metadata", s.origin, `{"label":"主力桌面"}`, true); w.Code != http.StatusOK {
		t.Fatalf("rename default desktop: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, "POST", "/api/desktop-instances/"+pendingID+"/metadata", s.origin, `{"label":"待登录工作台"}`, true); w.Code != http.StatusOK {
		t.Fatalf("rename pending desktop: %d %s", w.Code, w.Body.String())
	}
	var catalog struct {
		Accounts  []desktopEntry `json:"accounts"`
		Instances []desktopEntry `json:"instances"`
	}
	if w := request(s, "GET", "/api/desktop-instances", s.origin, "", true); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &catalog) != nil {
		t.Fatalf("catalog after rename: %d %s", w.Code, w.Body.String())
	}
	if len(catalog.Accounts) != 1 || catalog.Accounts[0].Label != "工作" {
		t.Fatalf("account label must stay unchanged: %+v", catalog.Accounts)
	}
	labels := map[string]string{}
	for _, item := range catalog.Instances {
		labels[item.ID] = item.Label
	}
	if labels["default"] != "主力桌面" || labels[instanceID] != "研发专用桌面" || labels[pendingID] != "待登录工作台" {
		t.Fatalf("unexpected catalog instance labels: %+v", labels)
	}
}

func TestDesktopDeleteHTTP(t *testing.T) {
	s := testServer(t)
	accountID := strings.Repeat("a", 24)
	instanceID := strings.Repeat("b", 24)
	pendingID := strings.Repeat("c", 24)
	if err := s.saveClaudeAccounts(claudeAccountList{
		Accounts:       []claudeAccount{{ID: accountID, Label: "工作", Number: 5, DesktopInstanceID: instanceID, DesktopStatus: "ready"}},
		PendingDesktop: pendingID,
		DesktopLabels:  map[string]string{instanceID: "自定义桌面", pendingID: "待删桌面"},
	}); err != nil {
		t.Fatal(err)
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, "https://claude.ai", "", true); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin delete: %d", w.Code)
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, s.origin, "", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated delete: %d", w.Code)
	}
	if w := request(s, "DELETE", "/api/desktop-instances/default", s.origin, "", true); w.Code != http.StatusBadRequest {
		t.Fatalf("default delete must be rejected: %d", w.Code)
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, s.origin, "", true); w.Code != http.StatusConflict {
		t.Fatalf("stopped vm delete must return 409: %d", w.Code)
	}
	if err := writePrivate(filepath.Join(s.instanceDir(), "cage-running.json"), map[string]int{"pid": os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	// Guest cleanup failure keeps the registry entry intact for retry.
	var calls []string
	s.desktopAction = func(_ context.Context, id string, _ claudeAccount, action string) error {
		calls = append(calls, action+":"+id)
		return errors.New("无法清理客机内的 Desktop 实例数据，暂未删除记录，请重试")
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, s.origin, "", true); w.Code != http.StatusBadGateway {
		t.Fatalf("failed guest cleanup: %d %s", w.Code, w.Body.String())
	}
	list, err := s.loadClaudeAccounts()
	if err != nil || list.Accounts[0].DesktopInstanceID != instanceID || list.DesktopLabels[instanceID] != "自定义桌面" {
		t.Fatalf("registry mutated after failed guest delete: %+v %v", list, err)
	}
	// Successful guest cleanup removes desktop binding and label while preserving the account.
	s.desktopAction = func(_ context.Context, id string, _ claudeAccount, action string) error {
		calls = append(calls, action+":"+id)
		return nil
	}
	beforeRev := s.desktopCatalogRevision.Load()
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, s.origin, "", true); w.Code != http.StatusOK {
		t.Fatalf("delete bound instance: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+pendingID, s.origin, "", true); w.Code != http.StatusOK {
		t.Fatalf("delete pending instance: %d %s", w.Code, w.Body.String())
	}
	if w := request(s, "DELETE", "/api/desktop-instances/"+instanceID, s.origin, "", true); w.Code != http.StatusNotFound {
		t.Fatalf("second delete must return 404: %d", w.Code)
	}
	if s.desktopCatalogRevision.Load() <= beforeRev {
		t.Fatal("delete did not advance desktopCatalogRevision")
	}
	list, err = s.loadClaudeAccounts()
	if err != nil || len(list.Accounts) != 1 || list.Accounts[0].ID != accountID || list.Accounts[0].DesktopInstanceID != "" || list.PendingDesktop != "" || len(list.DesktopLabels) != 0 {
		t.Fatalf("unexpected state after delete: %+v %v", list, err)
	}
	wantCalls := []string{"delete:" + instanceID, "delete:" + instanceID, "delete:" + pendingID}
	if strings.Join(calls, ",") != strings.Join(wantCalls, ",") {
		t.Fatalf("unexpected desktopAction calls: %v", calls)
	}
}

func TestLinuxAccountDesktopDeleteScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash script runs in Linux guest")
	}
	home := t.TempDir()
	bin := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	systemctl := filepath.Join(bin, "systemctl")
	sudo := filepath.Join(bin, "sudo")
	flock := filepath.Join(bin, "flock")
	scriptSystemctl := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + logPath + "\ncase \"$1\" in\n  show) echo active ;;\n  is-active) exit 1 ;;\nesac\nexit 0\n"
	scriptSudo := "#!/bin/sh\nexec \"$@\"\n"
	scriptFlock := "#!/bin/sh\nexit 0\n"
	for path, content := range map[string]string{systemctl: scriptSystemctl, sudo: scriptSudo, flock: scriptFlock} {
		if err := os.WriteFile(path, []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	targetID := strings.Repeat("a", 24)
	otherID := strings.Repeat("b", 24)
	targetDir := filepath.Join(home, ".local/share/desktop-profiles", targetID)
	otherDir := filepath.Join(home, ".local/share/desktop-profiles", otherID)
	accountDir := filepath.Join(home, ".local/share/cage/claude-accounts", targetID, "config")
	for _, dir := range []string{filepath.Join(targetDir, "data"), otherDir, accountDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	readonlyFile := filepath.Join(targetDir, "data", "locked")
	if err := os.WriteFile(readonlyFile, []byte("x"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetDir, "launch.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	runDelete := func(id string) {
		t.Helper()
		cmd := exec.Command("/bin/bash", "-c", linuxAccountDesktop, "--", id, "default", "delete")
		cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("delete %s failed: %v\n%s", id, err, out)
		}
	}
	runDelete(targetID)
	if _, err := os.Stat(targetDir); !os.IsNotExist(err) {
		t.Fatalf("target profile dir still exists: %v", err)
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Fatalf("other profile dir was affected: %v", err)
	}
	if _, err := os.Stat(accountDir); err != nil {
		t.Fatalf("claude account CLI config was affected: %v", err)
	}
	// Deleting an instance whose directory was never created succeeds without creating it.
	missingID := strings.Repeat("c", 24)
	runDelete(missingID)
	if _, err := os.Stat(filepath.Join(home, ".local/share/desktop-profiles", missingID)); !os.IsNotExist(err) {
		t.Fatalf("missing profile dir should not be created on delete: %v", err)
	}
	logged, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logged), "stop desktop-"+targetID+".service") || !strings.Contains(string(logged), "reset-failed desktop-"+targetID+".service") {
		t.Fatalf("expected systemctl stop and reset-failed, got:\n%s", logged)
	}
}

func TestLinuxAccountDesktopScriptWiresPortalAndIsolatedInput(t *testing.T) {
	if bash, err := exec.LookPath("bash"); err == nil {
		cmd := exec.Command(bash, "-n")
		cmd.Stdin = strings.NewReader(linuxAccountDesktop)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("linux-account-desktop.sh syntax error: %v\n%s", err, out)
		}
	}
	for _, want := range []string{
		"/usr/local/bin/cage-desktop-files --open",
		"/usr/local/bin/cage-desktop-files &",
		"export GTK_USE_PORTAL=1",
		"--xdg-portal-required-version=3",
		"/usr/local/bin/cage-input-session",
		"--property=PrivateTmp=yes",
	} {
		if !strings.Contains(linuxAccountDesktop, want) {
			t.Fatalf("linux-account-desktop.sh missing %q", want)
		}
	}
	if strings.Contains(linuxAccountDesktop, "BindPaths=/tmp/.X11-unix") {
		t.Fatal("linux-account-desktop.sh must keep /tmp/.X11-unix isolated under PrivateTmp")
	}
}
