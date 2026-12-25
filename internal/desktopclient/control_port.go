package desktopclient

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

const (
	ControllerFirstPort = 17777
	ControllerPortCount = 31
)

type controllerPortRecord struct {
	Port int `json:"port"`
}

// RecordedControllerPort returns this profile's saved loopback origin port, or 0.
func RecordedControllerPort(profile string) int {
	var record controllerPortRecord
	b, err := os.ReadFile(filepath.Join(profile, "control-port.json"))
	if err != nil || json.Unmarshal(b, &record) != nil || record.Port < 1024 || record.Port > 65535 {
		return 0
	}
	return record.Port
}

// IsControllerPort reports whether port is in the default controller range or
// recorded as this profile's controller origin.
func IsControllerPort(profile string, port uint16) bool {
	if port >= ControllerFirstPort && port < ControllerFirstPort+ControllerPortCount {
		return true
	}
	recorded := RecordedControllerPort(profile)
	return recorded != 0 && int(port) == recorded
}

// Reuse this profile's previous origin when its port is still available.
func ListenController(profile string) (net.Listener, int, error) {
	path := filepath.Join(profile, "control-port.json")
	if port := RecordedControllerPort(profile); port != 0 {
		if listener, err := ListenLoopback(port); err == nil {
			return listener, port, nil
		}
	}
	// Keep the existing preferred range for profiles upgrading without a
	// saved origin. The system assigns a port if the range is unavailable.
	for port := ControllerFirstPort; port < ControllerFirstPort+ControllerPortCount; port++ {
		if listener, err := ListenLoopback(port); err == nil {
			_ = WritePrivate(path, controllerPortRecord{Port: port})
			return listener, port, nil
		}
	}
	listener, err := ListenLoopback(0)
	if err != nil {
		return nil, 0, fmt.Errorf("无法在本机回环地址上监听工作台端口: %w", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if port < 1024 {
		listener.Close()
		return nil, 0, fmt.Errorf("系统分配的工作台端口 %d 无效", port)
	}
	// Losing the record only costs the stable origin, not the start.
	_ = WritePrivate(path, controllerPortRecord{Port: port})
	return listener, port, nil
}

func ListenLoopback(port int) (net.Listener, error) {
	return net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
}
