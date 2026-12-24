package managedproxy

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func linuxPhysicalInterface(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	routes, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", errors.New("无法读取 Linux IPv4 路由，请检查主机网络后重试")
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}
	physical, err := physicalNames(ctx, interfaces)
	if err != nil {
		return "", err
	}
	return linuxUplink(string(routes), interfaces, physical, "/", linuxVeth)
}

// Keep the container fallback out of isPhysicalLink. A veth must never make
// a bridge, a PPPoE lower link or a manual selection look like hardware.
func linuxUplink(routes string, interfaces []net.Interface, physical map[string]bool, root string, isVeth func(string) bool) (string, error) {
	usable := map[string]bool{}
	for _, iface := range interfaces {
		if physical[iface.Name] && iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 && routableIPv4(iface) != "" {
			usable[iface.Name] = true
		}
	}
	name, err := selectLinuxPhysicalInterface(routes, usable)
	if err == nil || !linuxContainer(root) {
		return name, err
	}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagPointToPoint != 0 || !validEgressName(iface.Name) {
			continue
		}
		if status, _ := classifyHostNIC(iface); status != egressNICOK {
			continue
		}
		dir := filepath.Join(root, "sys/class/net", iface.Name)
		index, err := os.ReadFile(filepath.Join(dir, "ifindex"))
		if err != nil || strings.TrimSpace(string(index)) != strconv.Itoa(iface.Index) {
			continue
		}
		// Require a standalone Ethernet pair, not a port of a bridge or bond.
		if _, err := os.Lstat(filepath.Join(dir, "master")); os.IsNotExist(err) && isVeth(iface.Name) {
			usable[iface.Name] = true
		}
	}
	return selectLinuxPhysicalInterface(routes, usable)
}

func linuxContainer(root string) bool {
	if data, err := os.ReadFile(filepath.Join(root, "run/systemd/container")); err == nil && strings.TrimSpace(string(data)) != "" {
		return true
	}
	for _, marker := range []string{"dev/.lxc-boot-id", ".dockerenv", "run/.containerenv"} {
		if info, err := os.Stat(filepath.Join(root, marker)); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// The kernel driver distinguishes veth from TAP, dummy, bridge and tunnel
// interfaces without relying on names or requiring a privileged helper.
func linuxVeth(name string) bool {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	info, err := unix.IoctlGetEthtoolDrvinfo(fd, name)
	return err == nil && unix.ByteSliceToString(info.Driver[:]) == "veth"
}

// 链路聚合与 VLAN 的最大嵌套层数，同时防止异常的 lower_* 链接成环。
const maxLowerLinkDepth = 8

// isPhysicalLink 判断网卡是否落在物理或云主机网卡上。PCI、USB 与 virtio
// 网卡带 device 父设备；bond、team、VLAN 和网桥没有，但其下层网卡以
// lower_<name> 呈现，至少一个下层网卡带 device 时同样接受。TUN、WireGuard、
// veth 及成员只有 veth 的网桥（如 docker0）追不到物理网卡，继续排除。
func isPhysicalLink(sysRoot, name string) bool {
	return physicalLinkAt(sysRoot, name, 0)
}

func physicalLinkAt(sysRoot, name string, depth int) bool {
	if depth > maxLowerLinkDepth || name == "" || strings.ContainsAny(name, "/\x00") {
		return false
	}
	dir := filepath.Join(sysRoot, name)
	if _, err := os.Stat(filepath.Join(dir, "device")); err == nil {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		lower, ok := strings.CutPrefix(entry.Name(), "lower_")
		if ok && physicalLinkAt(sysRoot, lower, depth+1) {
			return true
		}
	}
	return false
}

func selectLinuxPhysicalInterface(routes string, usable map[string]bool) (string, error) {
	candidates := map[string]*uplink{}
	for name := range usable {
		candidates[name] = &uplink{Name: name, Physical: true, IPv4: true}
	}
	for _, line := range strings.Split(routes, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		c := candidates[fields[0]]
		flags, flagErr := strconv.ParseUint(fields[3], 16, 32)
		metric, metricErr := strconv.ParseUint(fields[6], 10, 64)
		// Require an active default route; reject unreachable routes.
		if c == nil || flagErr != nil || metricErr != nil || flags&1 == 0 || flags&0x200 != 0 {
			continue
		}
		if !c.Routed || metric < c.Metric {
			c.Routed, c.Metric = true, metric
		}
	}
	if name, ok := bestUplink(candidates); ok {
		return name, nil
	}
	return "", errors.New("未找到带 IPv4 默认路由的物理或云主机网卡；Cage 外网保持关闭，请连接网络后重试")
}

func physicalNames(ctx context.Context, ifaces []net.Interface) (map[string]bool, error) {
	sessions, _ := os.ReadFile("/proc/net/pppoe")
	return linuxPhysicalNames(ctx, ifaces, "/sys/class/net", sessions, activePPPoE)
}

func manualEgressLinks(ctx context.Context, ifaces []net.Interface) (manualLinks, error) {
	physical, err := physicalNames(ctx, ifaces)
	if err != nil {
		return nil, err
	}
	links := manualLinks{}
	for _, iface := range ifaces {
		if physical[iface.Name] {
			links[iface.Name] = ""
		} else if id := linuxTunnelIdentity("/sys/class/net", iface); id != "" {
			links[iface.Name] = id
		}
	}
	return links, nil
}

// A TUN device can have any name. Check the kernel flags (not TAP),
// then tie the choice to the ifindex in this boot.
func linuxTunnelIdentity(root string, iface net.Interface) string {
	if !validEgressName(iface.Name) || iface.Flags&net.FlagPointToPoint == 0 || len(iface.HardwareAddr) != 0 {
		return ""
	}
	dir := filepath.Join(root, iface.Name)
	data, err := os.ReadFile(filepath.Join(dir, "tun_flags"))
	if err != nil {
		return ""
	}
	flags, err := strconv.ParseUint(strings.TrimSpace(string(data)), 0, 32)
	if err != nil || flags&(unix.IFF_TUN|unix.IFF_TAP) != unix.IFF_TUN {
		return ""
	}
	idx, err := os.ReadFile(filepath.Join(dir, "ifindex"))
	if err != nil || strings.TrimSpace(string(idx)) != strconv.Itoa(iface.Index) {
		return ""
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(boot) == 0 {
		return ""
	}
	return string(boot) + strconv.Itoa(iface.Index)
}

func linuxPhysicalNames(ctx context.Context, ifaces []net.Interface, sysRoot string, sessions []byte, active func(context.Context, map[string]bool) map[string]bool) (map[string]bool, error) {
	names := make(map[string]bool)
	for _, iface := range ifaces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names[iface.Name] = isPhysicalLink(sysRoot, iface.Name)
	}
	// /proc/net/pppoe gives the Ethernet interface, not the PPP interface
	// carrying the address. A manual selection can contain only the latter.
	lower := map[string]bool{}
	for line := range strings.SplitSeq(string(sessions), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			continue
		}
		id, err := strconv.ParseUint(fields[0], 16, 16)
		if err == nil && id != 0 && isPhysicalLink(sysRoot, fields[2]) {
			lower[fields[2]] = true
		}
	}
	if len(lower) == 0 {
		return names, nil
	}
	var verified map[string]bool
	for _, iface := range ifaces {
		if names[iface.Name] || iface.Flags&net.FlagPointToPoint == 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		kind, err := os.ReadFile(filepath.Join(sysRoot, iface.Name, "type"))
		if err != nil || strings.TrimSpace(string(kind)) != "512" { // ARPHRD_PPP
			continue
		}
		if verified == nil {
			verified = active(ctx, lower)
			if len(verified) == 0 {
				break
			}
		}
		names[iface.Name] = verified[iface.Name]
	}
	return names, ctx.Err()
}

const nmService = "org.freedesktop.NetworkManager"

// NetworkManager is optional. Never start it or trust a user-provided bus
// address to decide whether a tunnel can carry the physical uplink.
func activePPPoE(ctx context.Context, lower map[string]bool) map[string]bool {
	return activePPPoEOnBus(ctx, lower, "/run/dbus/system_bus_socket")
}

func activePPPoEOnBus(ctx context.Context, lower map[string]bool, socket string) map[string]bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	stream, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil
	}
	defer stream.Close()
	deadline, _ := ctx.Deadline()
	if err := stream.SetDeadline(deadline); err != nil {
		return nil
	}
	conn, err := dbus.NewConn(stream, dbus.WithContext(ctx))
	if err != nil {
		return nil
	}
	defer conn.Close()
	if conn.Auth([]dbus.Auth{dbus.AuthExternal(strconv.Itoa(os.Geteuid()))}) != nil || conn.Hello() != nil {
		return nil
	}
	var devices []dbus.ObjectPath
	nm := conn.Object(nmService, "/org/freedesktop/NetworkManager")
	if err := nm.CallWithContext(ctx, nmService+".GetDevices", dbus.FlagNoAutoStart).Store(&devices); err != nil {
		return nil
	}
	return nmPPPoENames(devices, lower, func(path dbus.ObjectPath, iface, key string) any {
		var value dbus.Variant
		err := conn.Object(nmService, path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", dbus.FlagNoAutoStart, iface, key).Store(&value)
		if err != nil {
			return nil
		}
		return value.Value()
	})
}

func nmPPPoENames(devices []dbus.ObjectPath, lower map[string]bool, get func(dbus.ObjectPath, string, string) any) map[string]bool {
	const device = nmService + ".Device"
	const connection = nmService + ".Connection.Active"
	const deviceActivated = uint32(100)
	const connectionActivated = uint32(2)
	names := map[string]bool{}
	for _, dev := range devices {
		parent, _ := get(dev, device, "Interface").(string)
		if !lower[parent] || get(dev, device, "State") != deviceActivated {
			continue
		}
		ip, _ := get(dev, device, "IpInterface").(string)
		active, _ := get(dev, device, "ActiveConnection").(dbus.ObjectPath)
		if ip == "" || ip == parent || active == "/" || !active.IsValid() {
			continue
		}
		if get(active, connection, "Type") == "pppoe" && get(active, connection, "Vpn") == false && get(active, connection, "State") == connectionActivated {
			names[ip] = true
		}
	}
	return names
}
