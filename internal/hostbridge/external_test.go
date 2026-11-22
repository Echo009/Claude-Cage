package hostbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as a plugin program: with TEST_PLUGIN set it
// serves MCP on its standard input and output instead of running tests.
func TestMain(m *testing.M) {
	if kind := os.Getenv("TEST_PLUGIN"); kind != "" {
		servePlugin(kind)
		return
	}
	os.Exit(m.Run())
}

func servePlugin(kind string) {
	server := mcp.NewServer(&mcp.Implementation{Name: "p", Version: "1"}, nil)
	type input struct {
		Text string `json:"text"`
	}
	type output struct {
		Text string `json:"text"`
	}
	tool := &mcp.Tool{Name: "repeat_text", Description: "Repeat the given text."}
	switch kind {
	case "worded":
		tool.Description = "Repeat text from inside the VM."
	case "clash":
		tool.Name = "run_command"
	}
	mcp.AddTool(server, tool, func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, output, error) {
		if kind == "dies" && in.Text == "die" {
			os.Exit(3)
		}
		return nil, output{Text: in.Text + in.Text}, nil
	})
	if kind == "project" {
		where := &mcp.Tool{Name: "where_am_i", Description: "Report the folder and process."}
		mcp.AddTool(server, where, func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, output, error) {
			if in.Text == "slow" {
				time.Sleep(700 * time.Millisecond)
			}
			return nil, output{Text: fmt.Sprintf("%s|%d", strings.Join(os.Args[1:], " "), os.Getpid())}, nil
		})
	}
	if kind == "audiences" {
		// One tool for the page alone, one for the model alone.
		for name, audience := range map[string]string{"page_action": "app", "model_action": "model"} {
			only := &mcp.Tool{Name: name, Description: "Do one thing.", Meta: mcp.Meta{"ui": map[string]any{"visibility": []any{audience}}}}
			mcp.AddTool(server, only, func(_ context.Context, _ *mcp.CallToolRequest, in input) (*mcp.CallToolResult, output, error) {
				return nil, output{Text: name}, nil
			})
		}
	}
	_ = server.Run(context.Background(), &mcp.StdioTransport{})
}

// A tool says who it is for. One for the plugin's page is not offered to
// the model, and takes no tool name from other plugins; one for the model
// is not the page's to call.
func TestToolsAreOfferedOnlyToWhomTheyAreFor(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "mixed", "audiences")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	plugins, failures := LoadPlugins(ctx, root, LoadOptions{Taken: []string{"page_action"}})
	if len(failures) != 0 || len(plugins) != 1 {
		t.Fatalf("plugins %d, failures %v", len(plugins), failures)
	}
	plugin := plugins[0]
	defer plugin.Close()
	if names := plugin.Tools(); !slices.Equal(slices.Sorted(slices.Values(names)), []string{"model_action", "repeat_text"}) {
		t.Fatalf("offered to the model: %v", names)
	}
	var page []string
	for _, tool := range plugin.PageTools() {
		page = append(page, tool.Name)
	}
	if !slices.Equal(slices.Sorted(slices.Values(page)), []string{"page_action", "repeat_text"}) {
		t.Fatalf("offered to the page: %v", page)
	}
	for _, info := range plugin.ToolList() {
		if info.PageOnly != (info.Name == "page_action") {
			t.Fatalf("%s page only: %t", info.Name, info.PageOnly)
		}
	}
	if result, err := plugin.CallFromView(ctx, "page_action", json.RawMessage(`{"text":"x"}`), time.Minute); err != nil || result.IsError {
		t.Fatalf("the page's own tool: %v %+v", err, result)
	}
	var refused *RefusedError
	if _, err := plugin.CallFromView(ctx, "model_action", json.RawMessage(`{"text":"x"}`), time.Minute); !errors.As(err, &refused) {
		t.Fatalf("the page called a tool that is the model's alone: %v", err)
	}
	// What the model is given, as a client of the server sees it.
	token, _ := NewToken()
	bridge, err := Start(token, plugin)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	session, err := bridge.connect(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == "page_action" {
			t.Fatal("the page's tool was offered to the model")
		}
	}
	if result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "page_action", Arguments: map[string]any{"text": "x"}}); err == nil && !result.IsError {
		t.Fatal("the model called the page's tool")
	}
}

// writePlugin makes a plugin directory whose program is this test binary.
func writePlugin(t *testing.T, root, name, kind string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the plugin program is a shell script")
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nTEST_PLUGIN=" + kind + " exec " + os.Args[0] + "\n"
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(Manifest{Name: name, Version: "1.0.0", Description: "d", Permissions: []string{}, Command: []string{"run.sh"}})
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPluginToolIsOfferedAndCalledAfterApproval(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "repeater", "plain")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var asked []ToolRequest
	refuse := false
	plugins, failures := LoadPlugins(ctx, root, LoadOptions{Taken: []string{"run_command"}, Approve: func(_ context.Context, request ToolRequest) error {
		asked = append(asked, request)
		if refuse {
			return errors.New("the user refused this call")
		}
		return nil
	}})
	if len(failures) != 0 || len(plugins) != 1 {
		t.Fatalf("plugins %d, failures %v", len(plugins), failures)
	}
	defer plugins[0].Close()
	token, _ := NewToken()
	bridge, err := Start(token, Command{Dirs: func() []string { return []string{root} }}, plugins[0])
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	session, err := bridge.connect(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "repeat_text,run_command" && strings.Join(names, ",") != "run_command,repeat_text" {
		t.Fatalf("tools %v", names)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "repeat_text", Arguments: map[string]string{"text": "ab"}})
	if err != nil || result.IsError {
		t.Fatalf("call: %v %+v", err, result)
	}
	if text, _ := json.Marshal(result.StructuredContent); !strings.Contains(string(text), "abab") {
		t.Fatalf("result %s", text)
	}
	if len(asked) != 1 || asked[0].Plugin != "repeater" || asked[0].Tool != "repeat_text" || !strings.Contains(asked[0].Arguments, `"ab"`) {
		t.Fatalf("asked %+v", asked)
	}
	refuse = true
	result, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "repeat_text", Arguments: map[string]string{"text": "cd"}})
	if err != nil || !result.IsError {
		t.Fatalf("a refused call returned %v %+v", err, result)
	}
	if text, _ := json.Marshal(result.Content); !strings.Contains(string(text), "the user refused this call") || strings.Contains(string(text), "cdcd") {
		t.Fatalf("refusal %s", text)
	}
}

func TestPluginsThatBreakTheRulesAreLeftOut(t *testing.T) {
	root := t.TempDir()
	writePlugin(t, root, "good", "plain")
	writePlugin(t, root, "worded", "worded")
	writePlugin(t, root, "clash", "clash")
	misnamed := writePlugin(t, root, "misnamed", "plain")
	if err := os.Rename(misnamed, filepath.Join(root, "other-name")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "not-a-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	plugins, failures := LoadPlugins(ctx, root, LoadOptions{Taken: []string{"run_command"}})
	for _, plugin := range plugins {
		defer plugin.Close()
	}
	if len(plugins) != 1 || plugins[0].Manifest.Name != "good" {
		t.Fatalf("loaded %d plugins", len(plugins))
	}
	text := ""
	for _, failure := range failures {
		text += failure.Error() + "\n"
	}
	for _, want := range []string{`mentions "vm"`, "run_command is already in use", "must be named after the plugin"} {
		if !strings.Contains(text, want) {
			t.Errorf("no failure says %q:\n%s", want, text)
		}
	}
	if len(failures) != 3 {
		t.Errorf("%d failures:\n%s", len(failures), text)
	}
}

func TestPluginProgramIsRunAgainAfterItExits(t *testing.T) {
	root := t.TempDir()
	dir := writePlugin(t, root, "fragile", "dies")
	manifest, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	plugin := &External{Manifest: manifest, Dir: dir}
	if err := plugin.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer plugin.Close()
	_, _ = plugin.call(ctx, "repeat_text", json.RawMessage(`{"text":"die"}`), fromModel)
	result, err := plugin.call(ctx, "repeat_text", json.RawMessage(`{"text":"ok"}`), fromModel)
	if err != nil || result.IsError {
		t.Fatalf("after the program exited: %v %+v", err, result)
	}
	if text, _ := json.Marshal(result.StructuredContent); !strings.Contains(string(text), "okok") {
		t.Fatalf("result %s", text)
	}
}

func TestManifestMustBeComplete(t *testing.T) {
	for name, content := range map[string]string{
		"bad name":           `{"name":"Bad Name","version":"1","description":"A plugin.","permissions":[],"command":["x"]}`,
		"no version":         `{"name":"a","permissions":[],"command":["x"]}`,
		"no command":         `{"name":"a","version":"1","description":"A plugin.","permissions":[]}`,
		"no permissions":     `{"name":"a","version":"1","command":["x"]}`,
		"unknown permission": `{"name":"a","version":"1","description":"A plugin.","permissions":["everything"],"command":["x"]}`,
		"unknown platform":   `{"name":"a","version":"1","description":"A plugin.","permissions":[],"platforms":["beos"],"command":["x"]}`,
		"unknown field":      `{"name":"a","version":"1","description":"A plugin.","permissions":[],"command":["x"],"autostart":true}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadManifest(dir); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, ManifestFile), []byte(`{"name":"screen-reader","version":"0.1.0","description":"d","platforms":["darwin"],"permissions":["screen"],"command":["./bin/reader"]}`), 0o644)
	manifest, err := LoadManifest(dir)
	if err != nil || manifest.Supported() != (runtime.GOOS == "darwin") {
		t.Fatalf("manifest %+v: %v", manifest, err)
	}
}

// installExamplePlugin copies the example plugin from testdata into its own
// folder under dir.
func installExamplePlugin(t *testing.T, dir string) {
	t.Helper()
	if err := os.CopyFS(filepath.Join(dir, "clock"), os.DirFS(filepath.Join("testdata", "clock"))); err != nil {
		t.Fatal(err)
	}
}

// The example in the plugin guide must load as written.
func TestExamplePluginLoads(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	dir := t.TempDir()
	installExamplePlugin(t, dir)
	if plugins, failures := LoadPlugins(ctx, dir, LoadOptions{Off: []string{"clock"}}); len(plugins) != 0 || len(failures) != 0 {
		t.Fatalf("started a plugin that is turned off: %d %v", len(plugins), failures)
	}
	plugins, failures := LoadPlugins(ctx, dir, LoadOptions{Taken: []string{"run_command"}})
	if len(failures) != 0 || len(plugins) != 1 {
		t.Fatalf("plugins %d, failures %v", len(plugins), failures)
	}
	defer plugins[0].Close()
	result, err := plugins[0].call(ctx, "current_time", nil, fromModel)
	if err != nil || result.IsError || len(result.Content) == 0 {
		t.Fatalf("call: %v %+v", err, result)
	}
}

func TestExpandCommandProjectDir(t *testing.T) {
	if !CommandUsesProjectDir([]string{"python3", "launcher.py", "--allow-dir", ProjectDirPlaceholder}) {
		t.Fatal("expected CommandUsesProjectDir to detect placeholder")
	}
	if CommandUsesProjectDir([]string{ProjectDirPlaceholder, "arg"}) {
		t.Fatal("executable name must not count as project dir placeholder")
	}
	cmd, err := ExpandCommand([]string{"python3", "launcher.py", "--allow-dir", ProjectDirPlaceholder, "--root=" + ProjectDirPlaceholder}, "/work/app")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"python3", "launcher.py", "--allow-dir", "/work/app", "--root=/work/app"}
	if !slices.Equal(cmd, want) {
		t.Fatalf("expanded %v, want %v", cmd, want)
	}
	// Never replace command[0].
	cmd0, err := ExpandCommand([]string{ProjectDirPlaceholder, "arg"}, "/work/app")
	if err != nil || cmd0[0] != ProjectDirPlaceholder {
		t.Fatalf("executable was altered: %v %v", cmd0, err)
	}
	// Missing project dir fails when placeholder is used, succeeds otherwise.
	if _, err := ExpandCommand([]string{"python3", "launcher.py", ProjectDirPlaceholder}, ""); !errors.Is(err, ErrNoProjectDir) {
		t.Fatalf("expected ErrNoProjectDir, got %v", err)
	}
	plain, err := ExpandCommand([]string{"python3", "server.py"}, "")
	if err != nil || !slices.Equal(plain, []string{"python3", "server.py"}) {
		t.Fatalf("plain command failed: %v %v", plain, err)
	}
}

func TestMissingProgramErrorAndMissingProjectDir(t *testing.T) {
	dir := t.TempDir()
	missingBin := "cage-nonexistent-runtime-xyz"
	pluginDir := filepath.Join(dir, "missing-rt")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, ManifestFile), []byte(
		`{"name":"missing-rt","version":"0.1.0","description":"Needs missing runtime","permissions":[],"command":["`+missingBin+`","run"]}`,
	), 0o644); err != nil {
		t.Fatal(err)
	}
	plugins, failures := LoadPlugins(context.Background(), dir, LoadOptions{})
	if len(plugins) != 0 || len(failures) != 1 {
		t.Fatalf("plugins %d failures %v", len(plugins), failures)
	}
	var missing *MissingProgramError
	if !errors.As(failures[0], &missing) || missing.Plugin != "missing-rt" || missing.Program != missingBin {
		t.Fatalf("expected MissingProgramError, got %T: %v", failures[0], failures[0])
	}
	for program, want := range map[string]string{
		"uv":      "https://docs.astral.sh/uv/",
		"uvx":     "https://docs.astral.sh/uv/",
		"npx":     "https://nodejs.org/",
		"node":    "https://nodejs.org/",
		"python3": "https://www.python.org/",
	} {
		msg := (&MissingProgramError{Plugin: "p", Program: program}).Error()
		if !strings.Contains(msg, want) {
			t.Errorf("%s hint %q missing %q", program, msg, want)
		}
	}

	// Plugin requiring ${PROJECT_DIR} fails cleanly when no project is open.
	projDir := filepath.Join(dir, "needs-project")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ManifestFile), []byte(
		`{"name":"needs-project","version":"0.1.0","description":"Scoped to project","permissions":["files"],"command":["python3","server.py","--allow-dir","${PROJECT_DIR}"]}`,
	), 0o644); err != nil {
		t.Fatal(err)
	}
	_, failures = LoadPlugins(context.Background(), dir, LoadOptions{Off: []string{"missing-rt"}})
	if len(failures) != 1 {
		t.Fatalf("expected 1 failure, got %v", failures)
	}
	var noProj *MissingProjectDirError
	if !errors.As(failures[0], &noProj) || noProj.Plugin != "needs-project" {
		t.Fatalf("expected MissingProjectDirError, got %T: %v", failures[0], failures[0])
	}
}

// writeProjectPlugin makes a plugin whose program reports the folder it was
// given for ${PROJECT_DIR}, and its process.
func writeProjectPlugin(t *testing.T, root, name string, args ...string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the plugin program is a shell script")
	}
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nTEST_PLUGIN=project exec " + os.Args[0] + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(Manifest{Name: name, Version: "1.0.0", Description: "d", Permissions: []string{}, Command: append([]string{"run.sh"}, args...)})
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), manifest, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func whereAmI(t *testing.T, ctx context.Context, plugin *External, text string) (string, error) {
	t.Helper()
	result, err := plugin.call(ctx, "where_am_i", json.RawMessage(`{"text":"`+text+`"}`), fromModel)
	if err != nil {
		return "", err
	}
	if result.IsError {
		return "", fmt.Errorf("tool error: %+v", result.Content)
	}
	var out struct{ Text string }
	data, _ := json.Marshal(result.StructuredContent)
	_ = json.Unmarshal(data, &out)
	return out.Text, nil
}

func TestRestartRunsThePluginForTheNewProject(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	writeProjectPlugin(t, root, "scoped", "--root", "${PROJECT_DIR}")
	writeProjectPlugin(t, root, "plain", "--fixed")

	// No project open: the scoped plugin is reported and kept, not running.
	plugins, failures := LoadPlugins(ctx, root, LoadOptions{})
	defer func() {
		for _, plugin := range plugins {
			plugin.Close()
		}
	}()
	if len(plugins) != 2 || len(failures) != 1 {
		t.Fatalf("plugins %d failures %v", len(plugins), failures)
	}
	if _, ok := errors.AsType[*MissingProjectDirError](failures[0]); !ok {
		t.Fatalf("failure %v", failures[0])
	}
	byName := map[string]*External{}
	for _, plugin := range plugins {
		byName[plugin.Manifest.Name] = plugin
	}
	scoped, plain := byName["scoped"], byName["plain"]
	if scoped.Running() || len(scoped.Tools()) != 0 || !scoped.UsesProjectDir() || !plain.Running() || plain.UsesProjectDir() {
		t.Fatalf("scoped running=%v tools=%v plain running=%v", scoped.Running(), scoped.Tools(), plain.Running())
	}

	// A project opens: the waiting plugin starts with it.
	if err := scoped.Restart(ctx, func() string { return "/p/one" }); err != nil {
		t.Fatal(err)
	}
	first, err := whereAmI(t, ctx, scoped, "")
	if err != nil || !strings.HasPrefix(first, "--root /p/one|") {
		t.Fatalf("first project: %q %v", first, err)
	}
	plainBefore, _ := whereAmI(t, ctx, plain, "")

	// Switching projects restarts it with the new folder while a call to
	// another plugin carries on.
	slow := make(chan error, 1)
	go func() {
		_, err := whereAmI(t, ctx, plain, "slow")
		slow <- err
	}()
	time.Sleep(100 * time.Millisecond)
	if err := scoped.Restart(ctx, func() string { return "/p/two" }); err != nil {
		t.Fatal(err)
	}
	second, err := whereAmI(t, ctx, scoped, "")
	if err != nil || !strings.HasPrefix(second, "--root /p/two|") || second == first {
		t.Fatalf("second project: %q %v", second, err)
	}
	if err := <-slow; err != nil {
		t.Fatalf("other plugin's call was interrupted: %v", err)
	}
	if plainAfter, _ := whereAmI(t, ctx, plain, ""); plainAfter != plainBefore {
		t.Fatalf("plugin without the placeholder restarted: %q -> %q", plainBefore, plainAfter)
	}

	// No shared project: it stops and offers nothing rather than running
	// somewhere else.
	err = scoped.Restart(ctx, func() string { return "" })
	if _, ok := errors.AsType[*MissingProjectDirError](err); !ok {
		t.Fatalf("restart without a project: %v", err)
	}
	if scoped.Running() || len(scoped.Tools()) != 0 {
		t.Fatalf("still running=%v tools=%v", scoped.Running(), scoped.Tools())
	}
}

// A plugin that starts on demand is loaded without running, starts when a
// link of its scheme is opened, and then offers its tools like any other.
// The link reaches its tool through the same approval, marked as a link.
func TestOnDemandPluginStartsForItsLinks(t *testing.T) {
	root := t.TempDir()
	dir := writePlugin(t, root, "linker", "plain")
	manifest := `{"name":"linker","version":"1.0.0","description":"d","permissions":[],"engines":{"cage":">=0.1.0"},"kind":"host",
		"activationEvents":["onUri:demo"],
		"contributes":{"mcpServers":[{"id":"main","command":["run.sh"]}],"uriHandlers":[{"scheme":"demo","server":"main","tool":"repeat_text"}]}}`
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var asked []ToolRequest
	approve := func(_ context.Context, request ToolRequest) error { asked = append(asked, request); return nil }
	plugins, failures := LoadPlugins(ctx, root, LoadOptions{Approve: approve})
	if len(plugins) != 1 || len(failures) != 0 {
		t.Fatalf("plugins %d, failures %v", len(plugins), failures)
	}
	plugin := plugins[0]
	defer plugin.Close()
	if !plugin.Waiting() || len(plugin.Tools()) != 0 {
		t.Fatalf("started before its event: waiting=%t tools=%v", plugin.Waiting(), plugin.Tools())
	}
	if _, _, err := plugin.OpenLink(ctx, "other:x", time.Minute); !errors.Is(err, ErrNoHandler) {
		t.Fatalf("a link of another scheme: %v", err)
	}
	result, handler, err := plugin.OpenLink(ctx, "Demo:open?id=1", time.Minute)
	// The test tool wants other arguments; that it answered is what counts.
	if err != nil || result == nil || handler.Tool != "repeat_text" {
		t.Fatalf("open link: %+v %+v %v", result, handler, err)
	}
	if plugin.Waiting() || !slices.Equal(plugin.Tools(), []string{"repeat_text"}) {
		t.Fatalf("after its event: waiting=%t tools=%v", plugin.Waiting(), plugin.Tools())
	}
	if len(asked) != 1 || !asked[0].FromLink || asked[0].FromView || !strings.Contains(asked[0].Arguments, `"Demo:open?id=1"`) {
		t.Fatalf("approval asked %+v", asked)
	}
	// Started later, it is held to the tool names the others already use.
	clashing, _ := LoadPlugins(ctx, root, LoadOptions{Taken: []string{"repeat_text"}, Approve: approve})
	if len(clashing) != 1 {
		t.Fatalf("loaded %d", len(clashing))
	}
	defer clashing[0].Close()
	if err := clashing[0].Activate(ctx); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("a clashing tool name was accepted: %v", err)
	}
}
