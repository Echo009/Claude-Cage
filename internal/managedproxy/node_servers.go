package managedproxy

import (
	"errors"
	"strings"
)

// Older imports retained Mihomo's case-insensitive spelling of peer fields.
func endpointOption(p map[string]any, key string) any {
	if v, ok := p[key]; ok {
		return v
	}
	for k, v := range p {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return nil
}

func wireGuardPeers(p map[string]any) ([]map[string]any, error) {
	switch list := endpointOption(p, "peers").(type) {
	case nil:
		return nil, nil
	case []map[string]any:
		return list, nil
	case []any:
		items := make([]map[string]any, 0, len(list))
		for _, entry := range list {
			peer, ok := entry.(map[string]any)
			if !ok {
				return nil, errors.New("WireGuard 节点的 peers 项必须为对象")
			}
			items = append(items, peer)
		}
		return items, nil
	default:
		return nil, errors.New("WireGuard 节点的 peers 必须为列表")
	}
}

// Mihomo uses the peers instead of the top-level endpoint whenever peers
// is non-empty. All peers of a node share a single outbound dialer.
func dialEndpoints(p map[string]any) []map[string]any {
	if p["type"] == "wireguard" {
		if peers, err := wireGuardPeers(p); err != nil || len(peers) > 0 {
			return peers
		}
	}
	return []map[string]any{p}
}

func nodeServers(p map[string]any) []string {
	endpoints := dialEndpoints(p)
	servers := make([]string, 0, len(endpoints))
	for _, endpoint := range endpoints {
		host, _ := endpointOption(endpoint, "server").(string)
		if host = strings.TrimSpace(host); host != "" {
			servers = append(servers, host)
		}
	}
	return servers
}

// SingleAddress is the endpoint the local node editor can change without
// guessing which peer the user intended. Never return the configuration map.
func (n Node) SingleAddress() (string, any, bool) {
	endpoints := dialEndpoints(n.Config)
	if len(endpoints) != 1 {
		return "", nil, false
	}
	endpoint := endpoints[0]
	server, _ := endpointOption(endpoint, "server").(string)
	return server, endpointOption(endpoint, "port"), true
}

// SetAddress updates only the address of an already loaded local node.
func (n Node) SetAddress(server string, port int) error {
	endpoints := dialEndpoints(n.Config)
	if len(endpoints) != 1 || endpoints[0] == nil {
		return errors.New("多个 WireGuard 对端需要通过 YAML 更新地址")
	}
	local := newLocalServers()
	if local.contains(server) {
		return ErrLocalProxyNode
	}
	endpoint := endpoints[0]
	if err := normalizeImportKeys(endpoint, "server", "port"); err != nil {
		return err
	}
	endpoint["server"], endpoint["port"] = server, port
	return nil
}
