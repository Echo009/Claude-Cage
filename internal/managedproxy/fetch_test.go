package managedproxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
	"go.yaml.in/yaml/v3"
)

func writeDNSAnswer(t *testing.T, w http.ResponseWriter, r *http.Request, mutate func(*dns.Msg)) {
	t.Helper()
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/dns-message" || r.Header.Get("Accept") != "application/dns-message" {
		t.Error("bootstrap changed its encrypted DNS request contract")
	}
	wire, _ := io.ReadAll(r.Body)
	var q dns.Msg
	if err := q.Unpack(wire); err != nil || len(q.Question) != 1 || q.Question[0].Qtype != dns.TypeA {
		t.Error("invalid bootstrap question", err)
		w.WriteHeader(400)
		return
	}
	answer := new(dns.Msg)
	answer.SetReply(&q)
	answer.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: q.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("8.8.8.8").To4()}}
	if mutate != nil {
		mutate(answer)
	}
	wire, err := answer.Pack()
	if err != nil {
		t.Error(err)
	}
	w.Header().Set("Content-Type", "application/dns-message")
	_, _ = w.Write(wire)
}

func TestInfrastructureDNSDoesNotWaitForBlockedResolver(t *testing.T) {
	started, canceled := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-r.Context().Done():
				close(canceled)
			case <-release:
			}
			return
		}
		select {
		case <-started:
		case <-r.Context().Done():
			return
		}
		writeDNSAnswer(t, w, r, nil)
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ip, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/blocked", server.URL + "/working"})
	if err != nil || ip.String() != "8.8.8.8" {
		t.Fatal("reachable resolver could not bypass blocked one", ip, err)
	}
	select {
	case <-canceled:
	case <-ctx.Done():
		t.Fatal("unused DNS query was not canceled")
	}
}

func TestInfrastructureDNSRejectsInvalidAnswersAndTriesOtherResolver(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*dns.Msg)
	}{
		{"wrong ID", func(m *dns.Msg) { m.Id++ }},
		{"not a reply", func(m *dns.Msg) { m.Response = false }},
		{"NXDOMAIN", func(m *dns.Msg) { m.Rcode = dns.RcodeNameError }},
		{"truncated", func(m *dns.Msg) { m.Truncated = true }},
		{"wrong question", func(m *dns.Msg) { m.Question[0].Name = "other.example." }},
		{"private IP", func(m *dns.Msg) { m.Answer[0].(*dns.A).A = net.ParseIP("127.0.0.1").To4() }},
		{"no answer", func(m *dns.Msg) { m.Answer = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mutate := tc.mutate
				if r.URL.Path == "/working" {
					mutate = nil
				}
				writeDNSAnswer(t, w, r, mutate)
			}))
			defer server.Close()
			ctx := context.Background()
			if _, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/invalid"}); err == nil {
				t.Fatal("invalid DNS response was accepted")
			}
			ip, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), []string{server.URL + "/invalid", server.URL + "/working"})
			if err != nil || ip.String() != "8.8.8.8" {
				t.Fatal("valid DNS alternative failed", ip, err)
			}
		})
	}
}

func TestInfrastructureDNSAllUnavailableAndCancellation(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
	}))
	defer server.Close()
	servers := []string{server.URL + "/one", server.URL + "/two"}
	if ip, err := resolveInfrastructureWith(context.Background(), "example.com", server.Client(), servers); err == nil || ip.IsValid() || !strings.Contains(err.Error(), "未使用系统 DNS 回退") {
		t.Fatal("all failed resolvers must fail closed", ip, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, endpoints := range [][]string{servers, nil} {
		if _, err := resolveInfrastructureWith(ctx, "example.com", server.Client(), endpoints); !errors.Is(err, context.Canceled) {
			t.Fatal("cancellation was not preserved", err)
		}
	}
}

func TestRuntimeUsesRedundantBootstrapWithoutChangingBusinessDNS(t *testing.T) {
	s, _ := Load(t.TempDir())
	if err := s.Import("test", "", []byte(testNodes), "source", 0, ""); err != nil {
		t.Fatal(err)
	}
	s.Selected = s.Sources[0].Nodes[0].ID
	wire, err := s.Runtime(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		DNS struct {
			Default []string `yaml:"default-nameserver"`
			Proxy   []string `yaml:"proxy-server-nameserver"`
			Names   []string `yaml:"nameserver"`
		} `yaml:"dns"`
		Rules []string `yaml:"rules"`
	}
	if err := yaml.Unmarshal(wire, &config); err != nil {
		t.Fatal(err)
	}
	want := BootstrapDNSURLs()
	if len(want) < 2 || !reflect.DeepEqual(config.DNS.Default, want) || !reflect.DeepEqual(config.DNS.Proxy, want) {
		t.Fatal("node bootstrap did not receive both DNS services", config.DNS)
	}
	if !reflect.DeepEqual(config.DNS.Names, []string{"https://1.1.1.1/dns-query#" + Group}) || (len(config.Rules) < 2 || config.Rules[0] != "IN-USER,cage,"+Group || config.Rules[len(config.Rules)-1] != "MATCH,REJECT") {
		t.Fatal("bootstrap fallback changed business routing", config)
	}
}

func TestBootstrapDNSUsesNumericEndpointsThatAnswerWhenOneIsDiscarded(t *testing.T) {
	want := []string{
		"https://223.5.5.5/dns-query",
		"https://223.6.6.6/dns-query",
		"https://1.12.12.12/dns-query",
		"https://1.1.1.1/dns-query",
	}
	if !reflect.DeepEqual(BootstrapDNSURLs(), want) {
		t.Fatalf("node resolver defaults = %v", BootstrapDNSURLs())
	}
	for _, raw := range want {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "https" || net.ParseIP(parsed.Hostname()) == nil {
			t.Fatalf("bootstrap DoH must be numeric HTTPS: %s", raw)
		}
	}
}

func TestInfrastructureDNSLiveIntegration(t *testing.T) {
	if os.Getenv("CAGE_TEST_BOOTSTRAP") != "1" {
		t.Skip("explicit host-network DNS test required")
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	ip, err := resolveInfrastructureWith(context.Background(), "example.com", client, BootstrapDNSURLs())
	if err != nil || !publicIP(ip) {
		t.Fatal("redundant encrypted DNS lookup failed", err)
	}
	// Inspect each service separately as a diagnostic. One may be unreachable
	// on this network; successful combined resolution is the required result.
	for _, endpoint := range BootstrapDNSURLs() {
		t.Run(endpoint, func(t *testing.T) {
			ip, err := resolveInfrastructureWith(context.Background(), "example.com", client, []string{endpoint})
			if err != nil || !publicIP(ip) {
				t.Log("DNS endpoint unavailable on this network", err)
				return
			}
			t.Log("DNS endpoint returned a usable public IPv4")
		})
	}
}

func TestHostSubscriptionUsesChosenProxyAndPinnedPublicIP(t *testing.T) {
	resolver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("resolver received subscription login")
		}
		writeDNSAnswer(t, w, r, nil)
	}))
	defer resolver.Close()
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com" || r.TLS.ServerName != "example.com" {
			t.Error("subscription authority or TLS name changed")
		}
		user, password, auth := r.BasicAuth()
		if auth != (r.URL.Path == "/with-login") || auth && (user != "reader" || password != "test-only") {
			t.Error("unexpected authorization at the subscription server")
		}
		io.WriteString(w, "proxies: []")
	}))
	defer origin.Close()
	for _, encrypted := range []bool{false, true} {
		var dnsCalls, sourceCalls atomic.Int32
		proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Error("CONNECT received subscription login")
			}
			if r.Method != "CONNECT" {
				http.Error(w, "unexpected proxy method", 400)
				return
			}
			var upstream string
			switch r.Host {
			case resolver.Listener.Addr().String():
				upstream = r.Host
				dnsCalls.Add(1)
			case "8.8.8.8:443":
				upstream = origin.Listener.Addr().String()
				sourceCalls.Add(1)
			default:
				t.Errorf("unvalidated proxy destination %s", r.Host)
				http.Error(w, "bad target", 400)
				return
			}
			conn, err := net.Dial("tcp", upstream)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			downstream, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer downstream.Close()
			buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
			buf.Flush()
			go io.Copy(conn, buf)
			io.Copy(downstream, conn)
		}))
		if encrypted {
			proxy.StartTLS()
		} else {
			proxy.Start()
		}
		defer proxy.Close()
		addr, _ := url.Parse(proxy.URL)
		host := origin.Client().Transport.(*http.Transport).Clone()
		host.ForceAttemptHTTP2 = true
		host.Proxy = func(r *http.Request) (*url.URL, error) {
			if r.URL.User != nil || r.Header.Get("Authorization") != "" || r.URL.Path != "" {
				t.Error("proxy routing received private subscription data")
			}
			return addr, nil
		}
		client := SubscriptionClient(subscriptionHostTransport{host, []string{resolver.URL}})
		data, _, err := Fetch(t.Context(), client, "https://example.com/test-token")
		if err != nil || string(data) != "proxies: []" || dnsCalls.Load() != 1 || sourceCalls.Load() != 1 {
			t.Fatalf("encrypted=%v data=%q err=%v dns=%d source=%d", encrypted, data, err, dnsCalls.Load(), sourceCalls.Load())
		}
		if _, _, err = Fetch(t.Context(), client, "https://reader:test-only@example.com/with-login"); err != nil || dnsCalls.Load() != 2 || sourceCalls.Load() != 2 {
			t.Fatalf("authenticated subscription did not follow the pinned route: %v", err)
		}
		if _, _, err = Fetch(t.Context(), client, "https://127.0.0.1/private"); err == nil {
			t.Fatal("private destination accepted")
		}
	}
}

type subscriptionRoundTrip func(*http.Request) (*http.Response, error)

func (f subscriptionRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSubscriptionBasicAuthScope(t *testing.T) {
	const raw = "https://reader%40sample:token%3Aone%2Btwo@sub.example.com/a?private=query"
	for _, tc := range []struct {
		dest         string
		auth, reject bool
	}{
		{"/same", true, false},
		{"https://sub.example.com/path", true, false},
		{"https://cdn.sub.example.com/file", false, false},
		{"https://sub.example.com:444/file", false, false},
		{"https://other.invalid/file", false, false},
		{"http://sub.example.com/file", false, true},
		{"https://fake:login@sub.example.com/file", false, true},
	} {
		t.Run(tc.dest, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: subscriptionRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				user, pass, auth := r.BasicAuth()
				if r.URL.User != nil || r.Header.Get("Referer") != "" {
					t.Fatal("request exposed a subscription URL")
				}
				if auth != (calls == 1 || tc.auth) || auth && (user != "reader@sample" || pass != "token:one+two") {
					t.Fatal("wrong authorization scope or decoded credentials")
				}
				resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("nodes"))}
				if calls == 1 || calls == 2 && !tc.auth {
					resp.StatusCode = 302
					if calls == 1 {
						resp.Header.Set("Location", tc.dest)
					} else {
						resp.Header.Set("Location", "https://sub.example.com/back")
					}
				}
				return resp, nil
			})}
			data, _, err := Fetch(t.Context(), client, raw)
			if tc.reject {
				if err == nil || calls != 1 || strings.Contains(err.Error(), "token") || strings.Contains(err.Error(), "reader") {
					t.Fatal("unsafe redirect or unredacted error")
				}
			} else if err != nil || string(data) != "nodes" || calls < 2 {
				t.Fatalf("download failed after %d requests: %v", calls, err)
			}
		})
	}
}

func TestSubscriptionBasicAuthRejectsAmbiguousCredentials(t *testing.T) {
	for _, raw := range []string{"http://reader:secret@sub.example.com", "https://reader%3Aextra:secret@sub.example.com", "https://reader:sec%0Aret@sub.example.com", "https://reader@sub.example.com", "https://reader:secret@sub.example.com/invalid#data"} {
		client := &http.Client{Transport: subscriptionRoundTrip(func(*http.Request) (*http.Response, error) {
			t.Fatal("invalid subscription sent a request")
			return nil, nil
		})}
		if _, _, err := Fetch(t.Context(), client, raw); err == nil || strings.Contains(err.Error(), "reader") {
			t.Fatal("invalid credentials accepted or displayed")
		}
	}
}
