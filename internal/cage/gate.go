package cage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/netguard"
	"github.com/miekg/dns"
)

const (
	GateClosed        = "closed"
	GateChecking      = "checking"
	GateOpen          = "open"
	GateLease         = 90 * time.Second
	DiagnosticHost    = "198.18.0.254"
	DiagnosticAddress = "198.18.0.254:80"
)

var ErrGateClosed = errors.New("Cage 外网未放行，请在工作台完成关键检查")

var hostLoopbackAddr = netip.AddrFrom4([4]byte{127, 0, 0, 1})

type GateCounters struct {
	TCPDenied     uint64 `json:"tcp_denied"`
	UDPDenied     uint64 `json:"udp_denied"`
	IPv6Denied    uint64 `json:"ipv6_denied"`
	PrivateDenied uint64 `json:"private_denied"`
	DNSDenied     uint64 `json:"dns_denied"`
	ProbeTCP      uint64 `json:"probe_tcp"`
	ProbeDNS      uint64 `json:"probe_dns"`
	FaultTCP      uint64 `json:"fault_tcp"`
	FaultDNS      uint64 `json:"fault_dns"`
}

type GateStatus struct {
	ChangedAt             time.Time     `json:"changed_at,omitzero"`
	SupportsObservedClose bool          `json:"supports_observed_close,omitempty"`
	Epoch                 uint64        `json:"epoch"`
	PolicyVerified        bool          `json:"policy_verified"`
	Policy                string        `json:"policy"`
	RunID                 string        `json:"run_id"`
	CheckID               string        `json:"check_id,omitempty"`
	CheckStartedAt        time.Time     `json:"check_started_at,omitempty"`
	Configuration         string        `json:"configuration"`
	Mode                  string        `json:"mode"`
	DNSUnavailable        bool          `json:"dns_unavailable,omitempty"`
	Fault                 bool          `json:"fault"`
	Until                 time.Time     `json:"until"`
	Reason                string        `json:"reason,omitempty"`
	Counters              GateCounters  `json:"counters"`
	Connections           int           `json:"connections"`
	Report                *SafetyReport `json:"report,omitempty"`
}

// EgressGate is owned by the hostagent, not by the guest or browser UI.
// Checking permits only the bounded synthetic diagnostic service. Public TCP
// and arbitrary DNS remain closed until the complete report is accepted.
type EgressGate struct {
	config                            Config
	mu                                sync.Mutex
	raw, diagnostic, failedDiagnostic *Egress
	state                             GateStatus
	lastDNSStart                      time.Time
	epoch                             uint64
	epochContext                      context.Context
	cancel                            context.CancelFunc
	leaseDeadline                     time.Time // monotonic deadline; state.Until holds the public wall-clock deadline
	timer                             *time.Timer
	connections                       map[*gateConn]struct{}
	probeRequests                     int
	hostPorts                         map[uint16]struct{}
	reservedLoopbackPort              func(uint16) bool
}

func NewEgressGate(cfg Config) (*EgressGate, error) {
	raw, err := NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	diagnostic, err := NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	failed, err := NewEgress(cfg)
	if err != nil {
		return nil, err
	}
	failed.connect = unavailableProxy{}
	diagnostic.client.Transport.(*http.Transport).DisableKeepAlives = true
	failed.client.Transport.(*http.Transport).DisableKeepAlives = true
	ctx, cancel := context.WithCancel(context.Background())
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		cancel()
		return nil, err
	}
	g := &EgressGate{config: cfg, raw: raw, diagnostic: diagnostic, failedDiagnostic: failed,
		epochContext: ctx, cancel: cancel, connections: make(map[*gateConn]struct{}),
		state: GateStatus{Policy: SafetyPolicyVersion, RunID: hex.EncodeToString(id[:]), Configuration: cfg.Fingerprint(), Mode: GateClosed, Reason: "等待关键检查"}}
	// DoH pools must obey revocation too; only this private transport can dial
	// the configured resolver hostname without accepting a guest-supplied host.
	raw.client.Transport.(*http.Transport).DialContext = g.dialDNS
	return g, nil
}

// SyncProxyRevision revokes every old connection/report while preserving the
// VM. A new proxy generation may carry its node's exit policy. Transports and
// guest settings stay identical. Completing a previously empty anchor is also
// allowed; both changes revoke authorization and require a fresh safety report.
func (g *EgressGate) SyncProxyRevision(cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	g.mu.Lock()
	before, after := g.config, cfg
	oldPolicy, newPolicy := before.ExitPolicy.Normalized(), after.ExitPolicy.Normalized()
	initialBinding := oldPolicy.NeedsBinding() && !newPolicy.NeedsBinding() &&
		oldPolicy.Mode == newPolicy.Mode && oldPolicy.Scope == newPolicy.Scope &&
		(oldPolicy.IP == "" || oldPolicy.IP == newPolicy.IP) &&
		(oldPolicy.CountryCode == "" || oldPolicy.CountryCode == newPolicy.CountryCode) &&
		(oldPolicy.Region == "" || oldPolicy.Region == newPolicy.Region) &&
		(oldPolicy.City == "" || oldPolicy.City == newPolicy.City)
	if before.ProxyRevision != after.ProxyRevision || initialBinding {
		before.ExitPolicy, after.ExitPolicy = ExitPolicy{}, ExitPolicy{}
	}
	before.ProxyRevision, after.ProxyRevision = "", ""
	if !reflect.DeepEqual(before, after) || cfg.ProxyRevision == "" {
		g.mu.Unlock()
		return errors.New("出口地址或环境设置变化需要重启环境")
	}
	connections := g.transitionLocked(GateClosed, false, "代理节点已变更，等待重新检查")
	g.config = cfg
	g.state.Configuration = cfg.Fingerprint()
	g.state.Report = nil
	g.mu.Unlock()
	closeGateConnections(connections)
	return nil
}

func (g *EgressGate) Status() GateStatus {
	g.mu.Lock()
	var expired []*gateConn
	if g.state.Mode != GateClosed && !g.leaseActiveLocked() {
		// A status request can arrive before the lease timer runs after wake.
		// Publish the actual closure and epoch that a recovery check must use.
		expired = g.transitionLocked(GateClosed, false, "检查或监测授权已到期")
	}
	s := g.state
	s.SupportsObservedClose = true
	s.Epoch = g.epoch
	s.PolicyVerified = g.raw.Allows("tcp", netip.MustParseAddrPort("1.1.1.1:443")) &&
		!g.raw.Allows("udp", netip.MustParseAddrPort("1.1.1.1:3478")) &&
		!g.raw.Allows("icmp", netip.MustParseAddrPort("1.1.1.1:1")) &&
		!g.raw.Allows("tcp", netip.MustParseAddrPort("[2606:4700:4700::1111]:443")) &&
		!g.raw.Allows("tcp", netip.MustParseAddrPort("127.0.0.1:17777"))
	s.Connections = len(g.connections)
	if s.Report != nil {
		r := *s.Report
		r.Checks = append([]SafetyCheck(nil), r.Checks...)
		s.Report = &r
	}
	g.mu.Unlock()
	closeGateConnections(expired)
	return s
}

// On macOS and Linux the monotonic clock can pause during suspend. Honor
// both the elapsed-time limit and the wall deadline advertised to the controller.
func (g *EgressGate) leaseActiveLocked() bool {
	return leaseActive(time.Now(), g.leaseDeadline, g.state.Until)
}

func leaseActive(now, elapsedDeadline, wallDeadline time.Time) bool {
	return now.Before(elapsedDeadline) && now.Before(wallDeadline)
}

func (g *EgressGate) validLocked(epoch uint64) bool {
	return g.epoch == epoch && g.state.Mode != GateClosed && g.leaseActiveLocked()
}

func (g *EgressGate) armLocked(duration time.Duration) {
	g.armUntilLocked(time.Now().Add(duration))
}

func (g *EgressGate) armUntilLocked(until time.Time) {
	if g.timer != nil {
		g.timer.Stop()
	}
	g.leaseDeadline = until
	g.state.Until = until.Round(0)
	g.refreshAccountDeadlinesLocked(nil, time.Time{})
	epoch := g.epoch
	g.timer = time.AfterFunc(time.Until(until), func() {
		g.mu.Lock()
		if epoch != g.epoch || g.leaseActiveLocked() {
			g.mu.Unlock()
			return
		}
		connections := g.transitionLocked(GateClosed, false, "检查或监测授权已到期")
		g.mu.Unlock()
		closeGateConnections(connections)
	})
}

// Caller holds mu; connection closure happens after unlocking. The epoch is
// invalidated before any connection can finish registering after a revoke.
func (g *EgressGate) transitionLocked(mode string, fault bool, reason string) []*gateConn {
	g.cancel()
	if g.timer != nil {
		g.timer.Stop()
	}
	g.epoch++
	g.epochContext, g.cancel = context.WithCancel(context.Background())
	g.state.ChangedAt = time.Now().UTC()
	g.state.Mode, g.state.Fault, g.state.Reason = mode, fault, reason
	g.state.DNSUnavailable = false
	g.leaseDeadline = time.Time{}
	g.state.Until = time.Time{}
	if mode == GateClosed {
		g.state.CheckID = ""
	}
	connections := make([]*gateConn, 0, len(g.connections))
	for c := range g.connections {
		connections = append(connections, c)
	}
	g.connections = make(map[*gateConn]struct{})
	return connections
}

func closeGateConnections(connections []*gateConn) {
	for _, c := range connections {
		_ = c.Close()
	}
}

func (g *EgressGate) Close(reason string) {
	g.mu.Lock()
	connections := g.transitionLocked(GateClosed, false, reason)
	g.mu.Unlock()
	closeGateConnections(connections)
}

// closeObserved revokes only the authorization sampled by the controller.
// An expired lease owns its own closure reason and recovery generation.
func (g *EgressGate) closeObserved(runID, configuration string, epoch uint64, reason string) bool {
	g.mu.Lock()
	if runID != g.state.RunID || configuration != g.state.Configuration || !g.validLocked(epoch) {
		g.mu.Unlock()
		return false
	}
	connections := g.transitionLocked(GateClosed, false, reason)
	g.mu.Unlock()
	closeGateConnections(connections)
	return true
}

func (g *EgressGate) BeginCheck() error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	g.mu.Lock()
	connections := g.transitionLocked(GateChecking, false, "关键检查进行中")
	g.state.CheckID = hex.EncodeToString(id[:])
	g.state.CheckStartedAt = time.Now()
	g.probeRequests = 0
	g.armLocked(3 * time.Minute)
	g.mu.Unlock()
	closeGateConnections(connections)
	return nil
}

func (g *EgressGate) SetFault(fault bool) error { return g.setFault(fault, nil) }

func (g *EgressGate) setFault(fault bool, expectedEpoch *uint64) error {
	g.mu.Lock()
	if expectedEpoch != nil && !g.validLocked(*expectedEpoch) {
		g.mu.Unlock()
		return ErrObservationSuperseded
	}
	if g.state.Mode != GateChecking || !g.validLocked(g.epoch) {
		g.mu.Unlock()
		return ErrGateClosed
	}
	until := g.leaseDeadline
	connections := g.transitionLocked(GateChecking, fault, "关键检查进行中")
	g.armUntilLocked(until)
	g.mu.Unlock()
	closeGateConnections(connections)
	return nil
}

func (g *EgressGate) Grant(report SafetyReport) error {
	g.mu.Lock()
	if g.state.Mode != GateChecking || !g.validLocked(g.epoch) || report.CheckID != g.state.CheckID || report.CreatedAt.Before(g.state.CheckStartedAt) {
		g.mu.Unlock()
		return errors.New("检测会话已失效，请重新检测")
	}
	if err := report.Authorizes(g.state.RunID, g.state.Configuration, time.Now()); err != nil {
		g.mu.Unlock()
		return err
	}
	connections := g.transitionLocked(GateOpen, false, "")
	g.state.CheckID = ""
	report.Checks = append([]SafetyCheck(nil), report.Checks...)
	g.state.Report = &report
	g.armReportLeaseLocked(report)
	g.mu.Unlock()
	closeGateConnections(connections)
	return nil
}

func (g *EgressGate) Renew(reportID string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.Mode != GateOpen || !g.validLocked(g.epoch) || g.state.Report == nil || g.state.Report.ID != reportID {
		return ErrGateClosed
	}
	if err := g.state.Report.Authorizes(g.state.RunID, g.state.Configuration, time.Now()); err != nil {
		return err
	}
	g.armReportLeaseLocked(*g.state.Report)
	return nil
}

func (g *EgressGate) armReportLeaseLocked(report SafetyReport) {
	now := time.Now()
	expiry := report.CreatedAt.Add(SafetyReportLifetime)
	// An in-process report can carry both clocks. Bound the lease by both
	// so its published wall deadline never extends past the report's expiry.
	remaining := min(GateLease, expiry.Sub(now), expiry.Round(0).Sub(now))
	g.armUntilLocked(now.Add(remaining))
}

// SetHostLoopbackAllow configures explicit 127.0.0.1 TCP ports that the VM
// gateway may reach directly while the gate is open. Management and local
// proxy ports, portless wildcards, and non-loopback rules are rejected and
// returned as human-readable skip reasons.
func (g *EgressGate) SetHostLoopbackAllow(rules []netguard.Rule, reserved func(uint16) bool) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reservedLoopbackPort = reserved
	if len(rules) == 0 {
		g.hostPorts = nil
		return nil
	}
	loopback4Prefix := netip.PrefixFrom(hostLoopbackAddr, 32)
	loopback6Prefix := netip.PrefixFrom(netip.IPv6Loopback(), 128)
	hasLoopback4 := make(map[uint16]bool, len(rules))
	for _, r := range rules {
		if r.Net == loopback4Prefix {
			hasLoopback4[r.Port] = true
		}
	}
	ports := make(map[uint16]struct{})
	var skipped []string
	for _, r := range rules {
		// netguard expands 'localhost' into both 127.0.0.1/32 and ::1/128.
		if r.Net == loopback6Prefix && hasLoopback4[r.Port] {
			continue
		}
		if !r.Net.Addr().Is4() || !r.Net.Contains(hostLoopbackAddr) {
			skipped = append(skipped, fmt.Sprintf("allow %s (port %d): ignored in Cage; only 127.0.0.1:<port> or localhost:<port> host loopback rules apply", r.Net, r.Port))
			continue
		}
		if r.Port == 0 {
			skipped = append(skipped, fmt.Sprintf("allow %s: ignored in Cage; an explicit TCP port is required", r.Net))
			continue
		}
		if g.isReservedLoopbackPortLocked(r.Port, reserved) {
			skipped = append(skipped, fmt.Sprintf("allow 127.0.0.1:%d: ignored in Cage; reserved management or proxy port", r.Port))
			continue
		}
		ports[r.Port] = struct{}{}
	}
	if len(ports) == 0 {
		g.hostPorts = nil
	} else {
		g.hostPorts = ports
	}
	return skipped
}

func (g *EgressGate) isReservedLoopbackPortLocked(port uint16, reserved func(uint16) bool) bool {
	if port == 0 || port == 17777 {
		return true
	}
	if p := proxyLoopbackPort(g.config); p != 0 && port == p {
		return true
	}
	return reserved != nil && reserved(port)
}

func proxyLoopbackPort(cfg Config) uint16 {
	u, err := url.Parse(cfg.ProxyURL)
	if err != nil {
		return 0
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || (!ip.IsLoopback() && !ip.IsUnspecified())) {
		return 0
	}
	p, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil {
		return 0
	}
	return uint16(p)
}

func (g *EgressGate) hostLoopbackAllowedLocked(network string, dst netip.AddrPort) bool {
	if network != "tcp" || len(g.hostPorts) == 0 || dst.Addr().Unmap() != hostLoopbackAddr {
		return false
	}
	if _, ok := g.hostPorts[dst.Port()]; !ok {
		return false
	}
	return !g.isReservedLoopbackPortLocked(dst.Port(), g.reservedLoopbackPort)
}

func (g *EgressGate) Allows(network string, dst netip.AddrPort) bool {
	return g.allows(network, dst, false)
}

// GuestAllows extends Allows with any explicit host loopback TCP ports
// configured for the VM gateway while the gate is open.
func (g *EgressGate) GuestAllows(network string, dst netip.AddrPort) bool {
	return g.allows(network, dst, true)
}

func (g *EgressGate) allows(network string, dst netip.AddrPort, allowHostLoopback bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	active := g.validLocked(g.epoch)
	if active && g.state.Mode == GateChecking && network == "tcp" && dst.String() == DiagnosticAddress {
		return true
	}
	public := g.raw.Allows(network, dst)
	if active && g.state.Mode == GateOpen && (public || (allowHostLoopback && g.hostLoopbackAllowedLocked(network, dst))) {
		return true
	}
	switch network {
	case "tcp":
		g.state.Counters.TCPDenied++
	case "udp":
		g.state.Counters.UDPDenied++
	}
	if dst.Addr().Is6() {
		g.state.Counters.IPv6Denied++
	}
	if !g.raw.public.Allows("tcp", dst) {
		g.state.Counters.PrivateDenied++
	}
	return false
}

func (g *EgressGate) operation(ctx context.Context, diagnostic bool) (context.Context, func(), uint64, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.validLocked(g.epoch) || (!diagnostic && g.state.Mode != GateOpen) || (diagnostic && g.state.Mode != GateChecking) {
		return nil, nil, 0, ErrGateClosed
	}
	child, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(g.epochContext, cancel)
	return child, func() { stop(); cancel() }, g.epoch, nil
}

func (g *EgressGate) track(c net.Conn, epoch uint64) (net.Conn, error) {
	return g.trackWithAccount(c, epoch, nil)
}

func (g *EgressGate) trackWithAccount(c net.Conn, epoch uint64, account *accountLease) (net.Conn, error) {
	g.mu.Lock()
	if !g.validLocked(epoch) || len(g.connections) >= 1024 {
		g.mu.Unlock()
		_ = c.SetDeadline(time.Now())
		_ = c.Close()
		return nil, ErrGateClosed
	}
	wrapped := &gateConn{Conn: c, gate: g, epoch: epoch, account: account}
	if account != nil {
		if err := wrapped.limitWriteLocked(); err != nil {
			g.mu.Unlock()
			_ = c.Close()
			return nil, err
		}
		account.stop = context.AfterFunc(account.permit, func() { _ = wrapped.Close() })
	}
	g.connections[wrapped] = struct{}{}
	g.mu.Unlock()
	return wrapped, nil
}

func (g *EgressGate) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dst, err := netip.ParseAddrPort(addr)
	if err != nil || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return nil, ErrGateClosed
	}
	if addr == DiagnosticAddress {
		return g.dialDiagnostic(ctx)
	}
	if !g.raw.Allows("tcp", dst) {
		return nil, ErrGateClosed
	}
	return g.dialDNS(ctx, network, addr)
}

// DialGuestContext dials guest TCP connections, routing configured host
// loopback ports directly on 127.0.0.1 under the same gate lease as proxy traffic.
func (g *EgressGate) DialGuestContext(ctx context.Context, network, addr string) (net.Conn, error) {
	dst, err := netip.ParseAddrPort(addr)
	if err != nil || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return nil, ErrGateClosed
	}
	if addr == DiagnosticAddress {
		return g.dialDiagnostic(ctx)
	}
	g.mu.Lock()
	hostLoopback := g.hostLoopbackAllowedLocked("tcp", dst)
	g.mu.Unlock()
	if hostLoopback {
		return g.dialHostLoopback(ctx, dst)
	}
	if !g.raw.Allows("tcp", dst) {
		return nil, ErrGateClosed
	}
	return g.dialDNS(ctx, network, addr)
}

func (g *EgressGate) dialHostLoopback(ctx context.Context, dst netip.AddrPort) (net.Conn, error) {
	ctx, done, epoch, err := g.operation(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	addr := netip.AddrPortFrom(hostLoopbackAddr, dst.Port()).String()
	c, err := (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	allowed := g.hostLoopbackAllowedLocked("tcp", dst)
	g.mu.Unlock()
	if !allowed {
		_ = c.Close()
		return nil, ErrGateClosed
	}
	return g.track(c, epoch)
}

// Shared guarded dial; the resolver is the only caller allowed to supply names.
func (g *EgressGate) dialDNS(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, done, epoch, err := g.operation(ctx, false)
	if err != nil {
		return nil, err
	}
	defer done()
	c, err := g.raw.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return g.track(c, epoch)
}

func (g *EgressGate) ExchangeDNS(ctx context.Context, query *dns.Msg) (*dns.Msg, error) {
	ctx, done, epoch, err := g.operation(ctx, false)
	if err != nil {
		g.mu.Lock()
		g.state.Counters.DNSDenied++
		g.mu.Unlock()
		return nil, err
	}
	defer done()
	started := time.Now()
	r, upstream, err := g.raw.resolveDNS(ctx, query)
	g.mu.Lock()
	valid := g.validLocked(epoch)
	// A late timeout must not undo recovery already observed on a newer
	// query. The fixed diagnostic probe uses a separate pool and no vote.
	if valid && upstream && ctx.Err() == nil && started.After(g.lastDNSStart) {
		g.lastDNSStart = started
		g.state.DNSUnavailable = err != nil
	}
	g.mu.Unlock()
	if !valid {
		return nil, ErrGateClosed
	}
	return r, err
}

type gateConn struct {
	net.Conn
	gate    *EgressGate
	epoch   uint64
	once    sync.Once
	account *accountLease // optional, protected by gate.mu
}

type accountLease struct {
	node          *nodeHandler
	permit        context.Context
	until         time.Time // socket limit, updated on successful node verification
	writeDeadline time.Time // caller's deadline, independent of renewals
	stop          func() bool
}

// Pending writes cannot be recalled after they return. Bound them at the
// socket by both leases and preserve any shorter deadline from the caller.
func (c *gateConn) limitWriteLocked() error {
	deadline := c.gate.leaseDeadline
	if c.account.until.Before(deadline) {
		deadline = c.account.until
	}
	if d := c.account.writeDeadline; !d.IsZero() && d.Before(deadline) {
		deadline = d
	}
	return c.Conn.SetWriteDeadline(deadline)
}

// A main gate renewal (nil permit) can change the limit for all accounts.
// An account renewal only updates connections from that exact authorization.
func (g *EgressGate) refreshAccountDeadlinesLocked(permit context.Context, until time.Time) {
	for c := range g.connections {
		if c.account == nil || (permit != nil && c.account.permit != permit) {
			continue
		}
		if permit != nil {
			c.account.until = until
		}
		if err := c.limitWriteLocked(); err != nil {
			c.account.until = time.Time{}
			go c.Close()
		}
	}
}

func (c *gateConn) SetWriteDeadline(t time.Time) error {
	if c.account == nil {
		return c.Conn.SetWriteDeadline(t)
	}
	c.gate.mu.Lock()
	defer c.gate.mu.Unlock()
	if !c.gate.validLocked(c.epoch) || c.account.permit.Err() != nil {
		return ErrGateClosed
	}
	c.account.writeDeadline = t
	return c.limitWriteLocked()
}

func (c *gateConn) SetDeadline(t time.Time) error {
	if c.account == nil {
		return c.Conn.SetDeadline(t)
	}
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *gateConn) valid() bool {
	// Check the authoritative node clock before taking the gate lock.
	// A delayed expiry callback must not keep sibling connections alive.
	if c.account != nil && !c.account.node.current(c.account.permit) {
		return false
	}
	c.gate.mu.Lock()
	defer c.gate.mu.Unlock()
	return c.gate.validLocked(c.epoch)
}

func (c *gateConn) Read(b []byte) (int, error) {
	if !c.valid() {
		_ = c.Close()
		return 0, ErrGateClosed
	}
	n, err := c.Conn.Read(b)
	if n > 0 && !c.valid() {
		_ = c.Close()
		return 0, ErrGateClosed
	}
	return n, err
}

func (c *gateConn) Write(b []byte) (int, error) {
	if !c.valid() {
		_ = c.Close()
		return 0, ErrGateClosed
	}
	n, err := c.Conn.Write(b)
	if err != nil && !c.valid() {
		_ = c.Close()
		return n, ErrGateClosed
	}
	return n, err
}

func (c *gateConn) CloseWrite() error {
	return closeWrite(c.Conn)
}

func (c *gateConn) Close() error {
	var err error
	c.once.Do(func() {
		_ = c.Conn.SetDeadline(time.Now())
		err = c.Conn.Close()
		c.gate.mu.Lock()
		if c.account != nil {
			c.account.stop()
		}
		delete(c.gate.connections, c)
		c.gate.mu.Unlock()
	})
	return err
}

type unavailableProxy struct{}

func (unavailableProxy) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("proxy outage drill")
}
