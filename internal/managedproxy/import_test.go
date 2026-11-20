package managedproxy

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestHysteria2SubscriptionAliasesPreserveTransportAndPin(t *testing.T) {
	profile := t.TempDir()
	s, _ := Load(profile)
	pin := strings.Repeat("ab", 32)
	data := `proxies:
 - {name: ordinary, type: socks5, server: 203.0.113.10, port: 1080}
 - {name: hopping, type: hysteria2, server: example.com, port: 35000, password: test-password, mport: 35000-39000, pinSHA256: "` + pin + `"}
`
	if err := s.Import("feedback", "", []byte(data), "feedback", 0, ""); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 2 {
		t.Fatalf("imported %d nodes, want 2", s.Count())
	}
	s.Selected = s.Sources[0].Nodes[1].ID
	runtime, err := s.Runtime(profile)
	if err != nil {
		t.Fatal(err)
	}
	var config struct{ Proxies []map[string]any }
	if err := yaml.Unmarshal(runtime, &config); err != nil {
		t.Fatal(err)
	}
	hy2 := config.Proxies[1]
	if hy2["ports"] != "35000-39000" || hy2["fingerprint"] != pin || hy2["mport"] != nil || hy2["pinSHA256"] != nil {
		t.Fatalf("aliases did not preserve transport and certificate pin: %v", hy2)
	}
	if os.Getenv("CAGE_PROXY_INTEGRATION") == "1" {
		if err := Validate(context.Background(), profile, s); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPartialSubscriptionImportReportsSkippedNodesAndDependencies(t *testing.T) {
	profile := t.TempDir()
	s, _ := Load(profile)
	data := `proxies:
 - {name: good, type: socks5, server: 203.0.113.10, port: 1080}
 - {name: unsupported, type: hysteria2, server: example.com, port: 443, password: secret-password, mport: secret-value}
 - {name: dependent, type: socks5, server: example.com, port: 1080, dialer-proxy: unsupported}
 - {name: unsafe, type: http, server: example.com, port: 80, ws-opts: {private-key: /private/secret-key}}
 - {name: cycle-a, type: http, server: example.com, port: 80, dialer-proxy: cycle-b}
 - {name: cycle-b, type: http, server: example.com, port: 80, dialer-proxy: cycle-a}
`
	if err := s.Import("partial", "", []byte(data), "partial", 0, ""); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 1 || s.Sources[0].Nodes[0].Name != "good" {
		t.Fatal("failed nodes or broken chains survived the import")
	}
	if err := s.Save(profile); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(profile)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(loaded.Sources[0])
	var report struct {
		Skipped []struct{ Name, Reason string }
	}
	if err := json.Unmarshal(b, &report); err != nil || len(report.Skipped) != 5 {
		t.Fatalf("missing durable import report: %s, %v", b, err)
	}
	issues, _ := json.Marshal(report.Skipped)
	if !strings.Contains(string(issues), "mport") || !strings.Contains(string(issues), "dependent") {
		t.Fatal("skipped nodes have no useful diagnosis", string(issues))
	}
	for _, secret := range []string{"secret-password", "secret-value", "/private/secret-key"} {
		if strings.Contains(string(issues), secret) {
			t.Fatal("import diagnosis leaked a field value")
		}
	}
}

func TestHysteria2InvalidOrConflictingAliasesSkipOnlyThatNode(t *testing.T) {
	pin := strings.Repeat("ab", 32)
	for _, fields := range []string{
		`mport: 35000-39000, ports: 45000-49000`,
		`MPORT: 35000-39000, PORTS: 45000-49000`,
		`mport: 35000-39000, MPORT: 35000-39000`,
		`pinSHA256: "` + pin + `", fingerprint: "` + strings.Repeat("cd", 32) + `"`,
		`PINSHA256: "` + pin + `", FINGERPRINT: "` + strings.Repeat("cd", 32) + `"`,
		`pinSHA256: invalid-private-pin`,
		`pinSHA256: ""`,
		`mport: ""`,
		`mport: 0-65536`,
		`mport: {nested: secret}`,
	} {
		s, _ := Load(t.TempDir())
		data := `proxies:
 - {name: good, type: http, server: 203.0.113.10, port: 8080}
 - {name: bad, type: hysteria2, server: example.com, port: 443, password: secret, ` + fields + `}
`
		if err := s.Import("test", "", []byte(data), "test", 0, ""); err != nil || s.Count() != 1 {
			t.Fatalf("fields %s: count=%d err=%v", fields, s.Count(), err)
		}
	}
}

func TestHysteria2EquivalentAliasesAndExplicitHopInterval(t *testing.T) {
	s, _ := Load(t.TempDir())
	upper := strings.TrimSuffix(strings.Repeat("AB:", 32), ":")
	data := `payload:
 - {name: hopping, type: hysteria2, server: example.com, password: secret, mport: "443/5000-6000", ports: "443,5000-6000", hop-interval: 45, pinSHA256: "` + upper + `", fingerprint: "` + strings.Repeat("ab", 32) + `"}
 - {name: single, type: hysteria2, server: example.com, password: secret, MPORT: 35000, PINSHA256: "` + upper + `"}
`
	if err := s.Import("equivalent", "", []byte(data), "test", 0, ""); err != nil || s.Count() != 2 {
		t.Fatalf("equivalent aliases were rejected: count=%d err=%v", s.Count(), err)
	}
	first, second := s.Sources[0].Nodes[0].Config, s.Sources[0].Nodes[1].Config
	if first["ports"] != "443,5000-6000" || first["hop-interval"] != 45 || second["ports"] != "35000" || second["fingerprint"] != strings.Repeat("ab", 32) {
		t.Fatal("normalization changed port hopping semantics")
	}
}

func TestAllSkippedImportPreservesLastGoodSourceAndReportsWithoutValues(t *testing.T) {
	s, _ := Load(t.TempDir())
	if err := s.Import("test", "", []byte(testNodes), "test", 0, ""); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(s)
	data := `proxies:
 - {name: first, type: hysteria2, server: example.com, password: private-password, pinSHA256: private-pin}
 - {name: second, type: http, server: example.com, port: 80, INTERFACE_NAME: private-field}
`
	err := s.Import("test", "", []byte(data), "test", 0, "")
	if err == nil || !strings.Contains(err.Error(), "2 个") || !strings.Contains(err.Error(), "first") || !strings.Contains(err.Error(), "pinSHA256") || !strings.Contains(err.Error(), "网络接口") {
		t.Fatal("all-skipped import did not identify the failed nodes", err)
	}
	if strings.Contains(err.Error(), "private-") {
		t.Fatal("all-skipped error leaked credentials or field values")
	}
	after, _ := json.Marshal(s)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("all-skipped import replaced the last good source")
	}
}

func TestRefreshRetainsSelectedExitAndTransitWhenSkipped(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		for _, bad := range []string{"entry", "exit"} {
			s, _ := Load(t.TempDir())
			data := `proxies:
 - {name: entry, type: http, server: 203.0.113.10, port: 8080}
 - {name: exit, type: http, server: 203.0.113.10, port: 8081, dialer-proxy: entry}
 - {name: spare, type: http, server: 203.0.113.10, port: 8082}
`
			if err := s.Import("test", "https://example.com/sub", []byte(data), "test", 24, ""); err != nil {
				t.Fatal(err)
			}
			s.Selected = s.Sources[0].Nodes[1].ID
			if explicit {
				s.Chain = []string{s.Sources[0].Nodes[0].ID, s.Selected}
			}
			before, _ := json.Marshal(s)
			broken := strings.Replace(data, "name: "+bad+",", "name: "+bad+", INTERFACE_NAME: secret,", 1)
			if err := s.Import("test", "https://example.com/sub", []byte(broken), "test", 24, ""); err == nil {
				t.Fatal("refresh accepted a missing active exit or transit")
			}
			after, _ := json.Marshal(s)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("failed refresh changed saved nodes, metadata or route")
			}
		}
	}
}

func TestDialerProxyResolvesSingleNodeGroup(t *testing.T) {
	data := `proxies:
  - {name: hop, type: socks5, server: 203.0.113.10, port: 1080}
  - {name: hop2, type: socks5, server: 203.0.113.11, port: 1080}
  - {name: residential, type: socks5, server: 203.0.113.20, port: 1080, dialer-proxy: SG-Hop}
  - {name: nested, type: socks5, server: 203.0.113.21, port: 1080, dialer-proxy: Outer}
  - {name: multi, type: socks5, server: 203.0.113.22, port: 1080, dialer-proxy: Pool}
  - {name: dynamic, type: socks5, server: 203.0.113.23, port: 1080, dialer-proxy: Filtered}
  - {name: direct, type: socks5, server: 203.0.113.24, port: 1080, dialer-proxy: Direct-Only}
  - {name: loop, type: socks5, server: 203.0.113.25, port: 1080, dialer-proxy: Loop-A}
proxy-groups:
  - {name: SG-Hop, type: url-test, proxies: [hop]}
  - {name: Outer, type: select, proxies: [SG-Hop]}
  - {name: Pool, type: url-test, proxies: [hop, hop2]}
  - {name: Filtered, type: select, proxies: [hop], filter: "HK"}
  - {name: Direct-Only, type: select, proxies: [DIRECT]}
  - {name: Loop-A, type: select, proxies: [Loop-B]}
  - {name: Loop-B, type: select, proxies: [Loop-A]}
`
	nodes, skipped, err := parseNodes([]byte(data), "groups")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, n := range nodes {
		ids[n.Name] = n.ID
	}
	for _, name := range []string{"residential", "nested"} {
		var config map[string]any
		for _, n := range nodes {
			if n.Name == name {
				config = n.Config
			}
		}
		if config == nil || config["dialer-proxy"] != ids["hop"] {
			t.Fatalf("%s did not keep its single-node group hop: %+v", name, config)
		}
	}
	reasons := map[string]string{}
	for _, issue := range skipped {
		reasons[issue.Name] = issue.Reason
	}
	for _, name := range []string{"multi", "dynamic", "direct", "loop"} {
		if !strings.Contains(reasons[name], "不能引用 DIRECT 或选择分组") {
			t.Errorf("%s: ambiguous group reference was accepted: %q", name, reasons[name])
		}
	}
	if len(nodes) != 4 {
		t.Fatalf("unexpected imported nodes: %v", ids)
	}
}

func TestInlineProvidersImportWithTopLevelNodes(t *testing.T) {
	data := `proxies:
  - {name: top-level, type: socks5, server: 203.0.113.10, port: 1080}
proxy-providers:
  remote:
    type: http
    url: https://example.invalid/sub
  inline-example:
    type: inline
    payload:
      - {name: inline-only, type: socks5, server: 203.0.113.11, port: 1080, dialer-proxy: top-level}
  inline-override:
    type: inline
    override: {dialer-proxy: top-level}
    payload:
      - {name: overridden, type: socks5, server: 203.0.113.12, port: 1080}
`
	nodes, skipped, err := parseNodes([]byte(data), "inline")
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != "top-level" || nodes[1].Name != "inline-only" || nodes[1].Config["dialer-proxy"] != nodes[0].ID {
		t.Fatalf("inline provider nodes were not imported in order: %+v", nodes)
	}
	if len(skipped) != 1 || skipped[0].Name != "overridden" || !strings.Contains(skipped[0].Reason, "override") {
		t.Fatalf("inline provider with override was not reported: %+v", skipped)
	}
	only := "proxy-providers:\n  p:\n    type: inline\n    payload:\n      - {name: a, type: socks5, server: 203.0.113.13, port: 1080}\n"
	if nodes, _, err := parseNodes([]byte(only), "only"); err != nil || len(nodes) != 1 {
		t.Fatalf("inline-only config did not import: %v %v", nodes, err)
	}
}

func TestSSHHostKeyDerivesAlgorithmsAndPreservesExplicit(t *testing.T) {
	edKey := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMockKeyData000000000000000000000000000000000"
	ecdsa256Key := "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABB"
	ecdsa384Key := "ecdsa-sha2-nistp384 AAAAE2VjZHNhLXNoYTItbmlzdHAzODQAAAAIbmlzdHAzODQAAABh"
	rsaKey := "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQC00000000000000000000000000000000000000000"

	cases := []struct {
		name     string
		yaml     string
		wantAlgs []string
		wantNil  bool
	}{
		{
			name:     "ed25519-only",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + edKey + `"]}]`,
			wantAlgs: []string{"ssh-ed25519"},
		},
		{
			name:     "ecdsa-nistp256",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + ecdsa256Key + `"]}]`,
			wantAlgs: []string{"ecdsa-sha2-nistp256"},
		},
		{
			name:     "ssh-rsa-expands-rfc8332",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + rsaKey + `"]}]`,
			wantAlgs: []string{"rsa-sha2-512", "rsa-sha2-256", "ssh-rsa"},
		},
		{
			name:     "multiple-keys-deduplicated-in-order",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + edKey + `", "` + ecdsa384Key + `", "` + edKey + ` comment", "` + rsaKey + `"]}]`,
			wantAlgs: []string{"ssh-ed25519", "ecdsa-sha2-nistp384", "rsa-sha2-512", "rsa-sha2-256", "ssh-rsa"},
		},
		{
			name:     "explicit-algorithms-preserved",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + edKey + `"], host-key-algorithms: [ecdsa-sha2-nistp256, ssh-ed25519]}]`,
			wantAlgs: []string{"ecdsa-sha2-nistp256", "ssh-ed25519"},
		},
		{
			name:     "underscore-aliases-normalized",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host_key: ["` + edKey + `"], host_key_algorithms: [ssh-ed25519]}]`,
			wantAlgs: []string{"ssh-ed25519"},
		},
		{
			name:     "underscore-host-key-derives-when-algorithms-empty",
			yaml:     `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, Host_Key: ["` + edKey + `"], host-key-algorithms: []}]`,
			wantAlgs: []string{"ssh-ed25519"},
		},
		{
			name:    "no-host-key-leaves-algorithms-unset",
			yaml:    `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw}]`,
			wantNil: true,
		},
		{
			name:    "unknown-key-type-leaves-algorithms-unset",
			yaml:    `proxies: [{name: a, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + edKey + `", "ssh-future-alg AAAA"]}]`,
			wantNil: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nodes, skipped, err := parseNodes([]byte(tc.yaml), "ssh-test")
			if err != nil || len(skipped) != 0 || len(nodes) != 1 {
				t.Fatalf("parseNodes failed: nodes=%d skipped=%+v err=%v", len(nodes), skipped, err)
			}
			raw, exists := nodes[0].Config["host-key-algorithms"]
			if tc.wantNil {
				if exists {
					t.Fatalf("expected no host-key-algorithms, got %#v", raw)
				}
				return
			}
			got, ok := stringList(raw)
			if !ok || !reflect.DeepEqual(got, tc.wantAlgs) {
				t.Fatalf("host-key-algorithms = %#v, want %#v", raw, tc.wantAlgs)
			}
			if _, hasAlias := nodes[0].Config["host_key"]; hasAlias {
				t.Fatal("host_key alias was not canonicalized")
			}
			if _, hasAlias := nodes[0].Config["host_key_algorithms"]; hasAlias {
				t.Fatal("host_key_algorithms alias was not canonicalized")
			}
		})
	}

	// Duplicate spellings of host-key or host-key-algorithms must be skipped cleanly.
	dupYAML := `proxies:
  - {name: good, type: http, server: 203.0.113.10, port: 8080}
  - {name: dup-key, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key: ["` + edKey + `"], host_key: ["` + edKey + `"]}
  - {name: dup-alg, type: ssh, server: 203.0.113.10, port: 22, username: root, password: pw, host-key-algorithms: [ssh-ed25519], host_key_algorithms: [ssh-ed25519]}
`
	nodes, skipped, err := parseNodes([]byte(dupYAML), "ssh-dup")
	if err != nil || len(nodes) != 1 || len(skipped) != 2 {
		t.Fatalf("duplicate SSH host-key spellings were not rejected: nodes=%d skipped=%+v err=%v", len(nodes), skipped, err)
	}
}
