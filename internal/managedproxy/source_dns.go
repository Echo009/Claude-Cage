package managedproxy

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrSourceNodeDNS marks a source rejected for its node resolver list alone:
// its nodes parsed, so "no importable nodes" would misstate the cause.
var ErrSourceNodeDNS = errors.New("unsupported source node DNS")

type sourceNodeDNSError struct{ error }

func (sourceNodeDNSError) Is(target error) bool { return target == ErrSourceNodeDNS }

// Adopt only safe remote HTTPS DoH entries from the subscription's node
// resolver list (up to 4 unique entries). Unsupported, local, non-HTTPS,
// credentialed, or fragmented Clash/Mihomo resolvers (such as plain IPs,
// system, dhcp://, udp://, tcp://, tls://, quic://, h3://, http://, or DoH
// URLs carrying #skip-cert-verify=true, #h3=true, etc.) are ignored
// rather than blocking node import or subscription refresh, so Cage falls back
// to its own verified node DNS when none can be safely adopted.
func subscriptionNodeDNS(data []byte) ([]string, error) {
	var input struct {
		DNS yaml.Node `yaml:"dns"`
	}
	if UnmarshalClashConfig(data, &input) != nil || input.DNS.Kind != yaml.MappingNode {
		return nil, nil // Share-link lists have no DNS configuration.
	}
	var dns struct {
		Servers []string `yaml:"proxy-server-nameserver"`
	}
	if input.DNS.Decode(&dns) != nil {
		return nil, nil
	}
	return FilterNodeDNS(dns.Servers), nil
}

// FilterNodeDNS returns up to 4 unique, safe remote HTTPS DoH resolver URLs
// from servers, ignoring non-HTTPS, local/private, credentialed, fragmented
// (e.g. #skip-cert-verify=true, #h3=true), malformed, or excess entries so
// real-world Clash/Mihomo profiles never block proxy import. A bare #DIRECT
// suffix is stripped and the URL kept: the core already dials node resolvers
// directly over the bound physical interface, which is what DIRECT selects.
func FilterNodeDNS(servers []string) []string {
	out, _ := nodeDNSList(servers, true)
	return out
}

// Manual edits fail as a unit. An imported profile may contain unsupported
// resolver types, which must not prevent its safe nodes from being imported.
func ValidateManualNodeDNS(servers []string) ([]string, error) {
	return nodeDNSList(servers, false)
}

func nodeDNSList(servers []string, importing bool) ([]string, error) {
	var out []string
	local := newLocalServers()
	for i, raw := range servers {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if base, fragment, ok := strings.Cut(raw, "#"); ok && fragment == "DIRECT" {
			raw = base
		}
		if err := checkNodeDNSAddress(raw, local, i+1); err != nil {
			if importing {
				continue
			}
			return nil, err
		}
		if !slices.Contains(out, raw) {
			out = append(out, raw)
			if importing && len(out) == 4 {
				break
			}
			if len(out) > 4 {
				return nil, sourceNodeDNSError{errors.New("节点 DNS 最多支持 4 个 HTTPS DoH 地址")}
			}
		}
	}
	return out, nil
}

// privateDNSHost reports a literal address inside a private, link-local or
// carrier-grade NAT range. A subscription must not point node lookups at the
// user's own network.
func privateDNSHost(host string) bool {
	addr, err := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || netip.MustParsePrefix("100.64.0.0/10").Contains(addr)
}

func checkNodeDNSAddress(raw string, local localServers, line int) error {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return sourceNodeDNSError{fmt.Errorf("第 %d 行节点 DNS 需要远程 HTTPS DoH 地址，不支持用户名、密码或除 #DIRECT 外的 # 参数", line)}
	}
	if local.contains(u.Hostname()) || privateDNSHost(u.Hostname()) {
		return sourceNodeDNSError{fmt.Errorf("第 %d 行节点 DNS 不能使用本机或内网地址", line)}
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return sourceNodeDNSError{fmt.Errorf("第 %d 行节点 DNS 端口无效", line)}
		}
	}
	return nil
}

// Preserve compatibility with saved lists from before private addresses
// were excluded at import. Hand-entered lists must never silently drop one.
func validateSourceDNS(servers []string) ([]string, error) {
	if len(servers) > 4 {
		return nil, sourceNodeDNSError{errors.New("订阅的节点 DNS 最多支持 4 个 HTTPS DoH 地址")}
	}
	var out []string
	local := newLocalServers()
	for i, raw := range servers {
		raw = strings.TrimSpace(raw)
		if u, err := url.Parse(raw); err == nil && privateDNSHost(u.Hostname()) {
			continue
		}
		if err := checkNodeDNSAddress(raw, local, i+1); err != nil {
			return nil, err
		}
		if !slices.Contains(out, raw) {
			out = append(out, raw)
		}
	}
	return out, nil
}

// PreserveCurrentNodeDNS lets a user keep a legacy hand-edited node_dns
// without sending its path or query parameters back to the workbench.
func PreserveCurrentNodeDNS(nodeDNS []string) ([]string, error) {
	servers, err := validateSourceDNS(nodeDNS)
	if err != nil {
		return nil, err
	}
	if len(servers) == 0 {
		return nil, errors.New("当前来源没有可保留的节点 DNS 地址，请改用手动指定")
	}
	return servers, nil
}

func dnsResolverHosts(servers []string) []string {
	var hosts []string
	for _, raw := range servers {
		if u, err := url.Parse(strings.TrimSpace(raw)); err == nil && u.Hostname() != "" && !slices.Contains(hosts, u.Hostname()) {
			hosts = append(hosts, u.Hostname())
		}
	}
	return hosts
}

// NodeDNSSummary exposes only hostnames. DoH paths and parameters may contain credentials.
func (src Source) NodeDNSSummary() (mode string, effectiveHosts, sourceHosts []string, canKeepCurrent bool) {
	sourceHosts = dnsResolverHosts(src.NodeDNS)
	if len(src.ManualNodeDNS) > 0 {
		return "custom", dnsResolverHosts(src.ManualNodeDNS), sourceHosts, false
	}
	if len(src.NodeDNS) > 0 {
		_, err := PreserveCurrentNodeDNS(src.NodeDNS)
		canKeepCurrent = err == nil
	}
	return "source", sourceHosts, sourceHosts, canKeepCurrent
}

func sameResolverSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func EqualSourceDNSPolicies(a, b map[string][]string) bool {
	return maps.EqualFunc(a, b, sameResolverSet)
}

func (s Store) SourceDNSPolicies() (map[string][]string, error) {
	return s.sourceDNSPolicies(s.BlockedNodes())
}

// The bundled core has a separate resolver/cache for proxy server domains.
// Exact policies there cannot alter business DNS or resolver bootstrapping.
// It keys policies by domain, not node/source; reject conflicting ownership
// rather than silently sending another source's queries to this resolver.
// The same resolvers in another order are the same ownership.
func (s Store) sourceDNSPolicies(blocked map[string]string) (map[string][]string, error) {
	policies := map[string][]string{}
	owners := map[string][]string{}
	for _, src := range s.Sources {
		var servers []string
		var err error
		if len(src.ManualNodeDNS) > 0 {
			servers, err = ValidateManualNodeDNS(src.ManualNodeDNS)
		} else {
			servers, err = validateSourceDNS(src.NodeDNS)
		}
		if err != nil {
			return nil, err
		}
		custom := len(servers) > 0
		if !custom {
			servers = s.NodeResolvers()
		}
		for _, node := range src.Nodes {
			if blocked[node.ID] != "" {
				continue
			}
			for _, host := range nodeServers(node.Config) {
				host = strings.ToLower(strings.TrimSuffix(host, "."))
				if _, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
					continue
				}
				if previous, ok := owners[host]; ok && !sameResolverSet(previous, servers) {
					return nil, errors.New("多个来源对同一节点域名指定了不同 DNS，无法隔离解析；请统一这些来源的节点 DNS 或移除冲突来源，原配置已保留")
				}
				owners[host] = servers
				if custom {
					if !exactDNSHost(host) {
						return nil, errors.New("使用订阅节点 DNS 时，节点服务器必须是具体域名或 IP，不能包含通配符或匹配规则")
					}
					policies[host] = servers
				}
			}
		}
	}
	return policies, nil
}

func exactDNSHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}
