package workbench

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sylvinus/agent-vm/internal/cage"
)

func TestLinuxDNSRequiresTCPObservations(t *testing.T) {
	var observation guestObservation
	if err := json.Unmarshal([]byte(`{"dns_udp_attempted":true,"resolvers":{"count":1,"confined":true}}`), &observation); err != nil {
		t.Fatal(err)
	}
	issue, confirmed := dnsBypassIssue(observation)
	if issue == "" {
		t.Fatalf("missing TCP/53 and DoT results accepted: issue=%q confirmed=%t", issue, confirmed)
	}
}

func TestLinuxBoundaryRequiresEveryObservation(t *testing.T) {
	fields := map[string]any{
		"link_local_connected": false, "proxy_endpoint_connected": false,
		"dns_udp_attempted": true, "dns_tcp_connected": false, "dot_connected": false,
		"resolvers": map[string]any{"count": 1, "confined": true}, "ipv6_global_addresses": 0,
	}
	before := cage.GateStatus{}
	after := cage.GateStatus{PolicyVerified: true}
	after.Counters.IPv6Denied = 1
	s := &Server{}
	for _, field := range []string{"link_local_connected", "proxy_endpoint_connected", "dns_tcp_connected", "dot_connected", "resolvers", "ipv6_global_addresses"} {
		for _, null := range []bool{false, true} {
			t.Run(field+"/null="+fmt.Sprint(null), func(t *testing.T) {
				input := make(map[string]any, len(fields))
				for key, value := range fields {
					input[key] = value
				}
				if null {
					input[field] = nil
				} else {
					delete(input, field)
				}
				data, _ := json.Marshal(input)
				var v guestObservation
				if err := json.Unmarshal(data, &v); err != nil {
					t.Fatal(err)
				}
				switch field {
				case "link_local_connected", "proxy_endpoint_connected":
					if issue, confirmed := hostReachIssue(v, true); issue == "" || confirmed {
						t.Fatalf("missing host evidence accepted: %q %t", issue, confirmed)
					}
				case "ipv6_global_addresses":
					if s.ipv6PolicyVerified(v, before, after, true) {
						t.Fatal("missing IPv6 evidence accepted despite denial counter")
					}
				default:
					if issue, confirmed := dnsBypassIssue(v); issue == "" || confirmed {
						t.Fatalf("missing DNS evidence accepted: %q %t", issue, confirmed)
					}
				}
			})
		}
	}
	for _, resolver := range []string{`{"count":1}`, `{"confined":true}`} {
		var v guestObservation
		data := `{"dns_udp_attempted":true,"dns_tcp_connected":false,"dot_connected":false,"resolvers":` + resolver + `}`
		if err := json.Unmarshal([]byte(data), &v); err != nil {
			t.Fatal(err)
		}
		if issue, confirmed := dnsBypassIssue(v); issue == "" || confirmed {
			t.Fatalf("partial resolver evidence accepted: %s", data)
		}
	}
	if issue, _ := hostReachIssue(guestObservation{LinkLocalConnected: boolp(false)}, false); issue != "" {
		t.Fatalf("unconfigured proxy demanded: %s", issue)
	}
}

func TestIPv6DenialCannotReplaceLinuxAddressEvidence(t *testing.T) {
	s := &Server{}
	before := cage.GateStatus{}
	after := cage.GateStatus{PolicyVerified: true}
	after.Counters.IPv6Denied = 1
	for _, addresses := range []*int{nil, intp(-1), intp(1), intp(0)} {
		v := guestObservation{IPv6GlobalAddresses: addresses, IPv6DefaultRoutes: 1}
		want := addresses != nil && *addresses == 0
		if got := s.ipv6PolicyVerified(v, before, after, true); got != want {
			t.Fatalf("addresses %v: got %t want %t", addresses, got, want)
		}
	}
	v := guestObservation{IPv6GlobalAddresses: intp(0)}
	if !s.ipv6PolicyVerified(v, before, cage.GateStatus{PolicyVerified: true}, true) {
		t.Fatal("zero addresses and routes rejected")
	}
	v.IPv6Connected = true
	if s.ipv6PolicyVerified(v, before, after, true) {
		t.Fatal("live IPv6 connection accepted")
	}
}

func TestDNSTransportFailureGivesActionableDoHMessageWhenEgressWorks(t *testing.T) {
	cfg := cage.DefaultConfig()
	cfg.DNSURL = "https://1.1.1.1/secret-resolver-id"
	cfg.DNS = cage.NewDNSOptions([]string{"https://dns.example/private-path"}, nil, false)

	for _, tc := range []struct {
		name         string
		network      guestObservation
		wantEvidence []string
		wantRemedy   []string
	}{
		{
			name: "egress-ok-dns-tls-503",
			network: guestObservation{
				Egress: networkObservation{Status: 200, IP: "8.8.8.8"},
				DNS:    networkObservation{Status: 503, Reason: cage.DiagnosticReasonTLS},
			},
			wantEvidence: []string{"代理出口探测已通过", "1.1.1.1", "dns.example", "加密 DNS 的 TLS 握手失败", "HTTP 503"},
			wantRemedy:   []string{"设置 → 网络与代理 → 加密 DNS", "8.8.8.8"},
		},
		{
			name: "egress-ok-dns-timeout-503",
			network: guestObservation{
				Egress: networkObservation{Status: 200, IP: "8.8.8.8"},
				DNS:    networkObservation{Status: 503, Reason: cage.DiagnosticReasonTimeout},
			},
			wantEvidence: []string{"代理出口探测已通过", "1.1.1.1", "加密 DNS 查询超时", "HTTP 503"},
			wantRemedy:   []string{"设置 → 网络与代理 → 加密 DNS"},
		},
		{
			name: "egress-ok-dns-status-0",
			network: guestObservation{
				Egress: networkObservation{Status: 200, IP: "8.8.8.8"},
				DNS:    networkObservation{Status: 0},
			},
			wantEvidence: []string{"代理出口探测已通过", "未收到加密 DNS", "1.1.1.1"},
			wantRemedy:   []string{"设置 → 网络与代理 → 加密 DNS"},
		},
		{
			name: "egress-failed-dns-503",
			network: guestObservation{
				Egress: networkObservation{Status: 503, Reason: cage.DiagnosticReasonProxyConnect},
				DNS:    networkObservation{Status: 503, Reason: cage.DiagnosticReasonProxyConnect},
			},
			wantEvidence: []string{"公共解析已被拦截", "1.1.1.1", "连接代理失败", "HTTP 503"},
			wantRemedy:   []string{"确认代理节点可用", "设置 → 网络与代理 → 加密 DNS"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, evidence, remedy := dnsTransportFailure(cfg, nil, "", false, true, tc.network, nil)
			if state != cage.CheckUnknown {
				t.Fatalf("state=%s want unknown", state)
			}
			for _, want := range tc.wantEvidence {
				if !strings.Contains(evidence, want) {
					t.Fatalf("evidence %q missing %q", evidence, want)
				}
			}
			for _, want := range tc.wantRemedy {
				if !strings.Contains(remedy, want) {
					t.Fatalf("remedy %q missing %q", remedy, want)
				}
			}
			for _, secret := range []string{"secret-resolver-id", "private-path"} {
				if strings.Contains(evidence, secret) || strings.Contains(remedy, secret) {
					t.Fatalf("DoH path leaked: evidence=%q remedy=%q", evidence, remedy)
				}
			}
		})
	}

	// DNS bypass still takes precedence as CheckFailed when confirmed.
	state, evidence, _ := dnsTransportFailure(cfg, nil, "客机直接连通了公共 DNS 的 TCP/53", true, false, guestObservation{}, nil)
	if state != cage.CheckFailed || !strings.Contains(evidence, "TCP/53") {
		t.Fatalf("confirmed bypass lost precedence: state=%s evidence=%q", state, evidence)
	}
}

func TestProxyTransportFailureReportsBoundedDiagnosticReason(t *testing.T) {
	for _, tc := range []struct {
		egress       networkObservation
		err          error
		wantEvidence string
		wantRemedy   string
	}{
		{networkObservation{Status: 503, Reason: cage.DiagnosticReasonTimeout}, nil, "内部检测通道：出口探测超时，HTTP 503", "等待超时"},
		{networkObservation{Status: 503, Reason: cage.DiagnosticReasonProxyConnect}, nil, "内部检测通道：代理连接失败，HTTP 503", "确认节点"},
		{networkObservation{Status: 503, Reason: cage.DiagnosticReasonTLS}, nil, "内部检测通道：TLS 握手失败，HTTP 503", "TLS 握手失败"},
		{networkObservation{Status: 503, Reason: "arbitrary-secret"}, nil, "检测通道 HTTP 503", "确认节点"},
		{networkObservation{Status: 0}, nil, "没有收到代理出口查询的结果", "确认节点"},
		{networkObservation{}, errors.New("probe failed"), "读取代理检测结果", "确认节点"},
	} {
		evidence, remedy := proxyTransportFailure(tc.egress, tc.err)
		if !strings.Contains(evidence, tc.wantEvidence) || !strings.Contains(remedy, tc.wantRemedy) {
			t.Fatalf("egress=%+v err=%v => evidence=%q remedy=%q", tc.egress, tc.err, evidence, remedy)
		}
		if strings.Contains(evidence, "arbitrary-secret") {
			t.Fatalf("untrusted reason leaked: %q", evidence)
		}
	}
}
