package workbench

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sylvinus/agent-vm/internal/hostbridge"
)

// Tailscale runs as a plugin inside the environment: its node is the
// plugin's MCP server, started and stopped with the other plugins. The
// program itself is installed in the environment as before.
const (
	tailnetPlugin        = "tailscale"
	tailnetPluginVersion = "1.104.5"
	tailnetPluginDesc    = "A private network between your devices: reach their services and sign in to them over SSH."
)

// tailnetView is the plugin's page, written into its folder beside the
// manifest.
//
//go:embed tailnet_view
var tailnetView embed.FS

// tailnetIcon is the plugin's sidebar and catalog icon.
//
//go:embed tailnet_icon.svg
var tailnetIcon []byte

// tailnetOpenURLs are the addresses the Tailscale page may open in the
// workbench browser, including a configured custom Headscale control server.
func tailnetOpenURLs(controlURL string) []string {
	urls := []string{"https://login.tailscale.com/*", "http://127.0.0.1:*/*"}
	if controlURL != "" {
		pattern := controlURL + "/*"
		if hostbridge.ValidOpenURL(pattern) {
			urls = append(urls, pattern)
		}
	}
	return urls
}

func tailnetPluginManifestFor(controlURL string) string {
	manifest := map[string]any{
		"name":        tailnetPlugin,
		"displayName": "Tailscale",
		"version":     tailnetPluginVersion,
		"description": tailnetPluginDesc,
		"engines":     map[string]string{"cage": ">=0.1.8"},
		"kind":        hostbridge.KindGuest,
		"icon":        "icon.svg",
		"permissions": []string{"network"},
		"categories":  []string{"network"},
		"contributes": map[string]any{
			"mcpServers": []map[string]any{
				{"id": "node", "command": []string{"/usr/local/bin/tailnet", "mcp"}},
			},
			"views": []map[string]any{
				{
					"id":       "tailscale",
					"title":    "Tailscale",
					"entry":    "view/index.html",
					"server":   "node",
					"openUrls": tailnetOpenURLs(controlURL),
				},
			},
		},
	}
	data, _ := json.MarshalIndent(manifest, "", "  ")
	return string(data) + "\n"
}

// tailnetCatalogView describes Tailscale as a bundled optional plugin in the
// plugin catalog so users discover, install, disable and remove it like any
// other plugin.
func (s *Server) tailnetCatalogView() hostCatalogView {
	cfg, _ := loadTailnetConfig(s.profile)
	return hostCatalogView{
		Name:        tailnetPlugin,
		DisplayName: "Tailscale",
		Version:     tailnetPluginVersion,
		Description: tailnetPluginDesc,
		Permissions: []string{"network"},
		Categories:  []string{"network"},
		Kind:        hostbridge.KindGuest,
		Contributes: &hostContributesView{
			Views: []hostViewView{{
				ID:       "tailscale",
				Title:    "Tailscale",
				OpenURLs: tailnetOpenURLs(cfg.ControlURL),
			}},
			URIHandlers: []hostSchemeView{},
			MCPServers:  []hostServerView{{ID: "node"}},
		},
		Supported: true,
		Installed: s.tailnetPluginInstalled(),
	}
}

// tailnetTools are the plugin's tools for the actions of the workbench.
var tailnetTools = map[string]string{
	"status": "status", "connect": "connect", "login": "login", "disconnect": "disconnect", "logout": "logout",
	"control-server": "set_control_url", "add-key": "add_key", "remove-key": "remove_key", "open-service": "open_service", "acknowledge-rename": "acknowledge_rename",
}

func (s *Server) tailnetPluginDir() string { return filepath.Join(s.hostPluginDir(), tailnetPlugin) }

// tailnetPluginInstalled reports whether the plugin's folder is there.
func (s *Server) tailnetPluginInstalled() bool {
	_, err := os.Stat(filepath.Join(s.tailnetPluginDir(), hostbridge.ManifestFile))
	return err == nil
}

// ensureTailnetPlugin writes the plugin's folder once the program is
// installed in the environment, and reports whether anything changed. The
// user asked for Tailscale by installing it, so its actions are not asked
// about again; the grant can be taken back on the plugin's page like any
// other.
func (s *Server) ensureTailnetPlugin() (bool, error) {
	fresh := !s.tailnetPluginInstalled()
	assetsChanged, err := s.writeTailnetAssets()
	if err != nil {
		return false, err
	}
	cfg, _ := loadTailnetConfig(s.profile)
	wantManifest := tailnetPluginManifestFor(cfg.ControlURL)
	path := filepath.Join(s.tailnetPluginDir(), hostbridge.ManifestFile)
	if current, err := os.ReadFile(path); err == nil && string(current) == wantManifest {
		return assetsChanged, nil
	}
	if err := os.MkdirAll(s.tailnetPluginDir(), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, []byte(wantManifest), 0o644); err != nil {
		return false, err
	}
	if fresh {
		if err := s.hostGrantStore().grant(hostGrantPlugin+tailnetPlugin, []string{"network"}); err != nil {
			return true, err
		}
	}
	return true, nil
}

// writeTailnetAssets writes the plugin's icon and sandboxed view files beside
// the manifest, reporting whether any file was added or updated.
func (s *Server) writeTailnetAssets() (bool, error) {
	changed := false
	iconPath := filepath.Join(s.tailnetPluginDir(), "icon.svg")
	if current, err := os.ReadFile(iconPath); err != nil || !bytes.Equal(current, tailnetIcon) {
		if err := os.MkdirAll(s.tailnetPluginDir(), 0o755); err != nil {
			return false, err
		}
		if err := os.WriteFile(iconPath, tailnetIcon, 0o644); err != nil {
			return false, err
		}
		changed = true
	}
	err := fs.WalkDir(tailnetView, "tailnet_view", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := tailnetView.ReadFile(name)
		if err != nil {
			return err
		}
		target := filepath.Join(s.tailnetPluginDir(), "view", filepath.Base(name))
		if current, err := os.ReadFile(target); err == nil && bytes.Equal(current, data) {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		changed = true
		return os.WriteFile(target, data, 0o644)
	})
	return changed, err
}

var errTailnetNotRunning = errors.New("the plugin is not running")

// callTailnet calls one of the running plugin's tools, as its page would.
func (s *Server) callTailnet(ctx context.Context, tool string, arguments json.RawMessage) (*mcp.CallToolResult, error) {
	if s.tailnetTool != nil {
		return s.tailnetTool(ctx, tool, arguments)
	}
	s.mu.Lock()
	tools := s.hostTools
	s.mu.Unlock()
	if tools != nil {
		for _, plugin := range tools.plugins {
			if plugin.Manifest.Name == tailnetPlugin {
				return plugin.CallFromView(ctx, tool, arguments, 0)
			}
		}
	}
	return nil, errTailnetNotRunning
}
