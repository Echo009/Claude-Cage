package guestprofile

import (
	"os/exec"
	"strings"
	"testing"
)

func TestLinuxAccountsAndRoles(t *testing.T) {
	p, e := New(Options{Username: "alex", BrowserUsername: "web"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux("User=cage-browser\nGroup=cage-audio\nUser=cage\nsudo -H -u cage cat /home/cage/file\nsudo useradd --create-home --shell /bin/bash cage-browser\ncage-browser ALL=(cage) NOPASSWD: /usr/local/bin/tool\nsystemctl restart cage-browser.service\nmessage['source'] = 'cage-browser'\naccount = pwd.getpwnam(user)\n")
	for _, want := range []string{"User=web\n", "Group=cage-audio\n", "User=alex\n", "-u alex cat /home/alex/file", "/bin/bash web", "web ALL=(alex)", "restart cage-browser.service", "message['source'] = 'cage-browser'", "'cage': 'alex', 'cage-browser': 'web'"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if p.Linux(s) != s {
		t.Fatal("rendering is not idempotent")
	}
}

func TestLinuxDimensionsAndBrowser(t *testing.T) {
	p, e := New(Options{AudioName: "speakers", AudioDescription: "My Audio", ExtensionName: "My Tabs", WebGL: "disabled", Canvas: "blocked"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux(`load-module module-null-sink sink_name=cage_output sink_properties=device.description=Cage
set-default-source cage_output.monitor
const flags = ["--no-first-run", "--window-size=1440,900"];
const directory = "/usr/local/lib/cage-split";
{"name": "Cage browser panes"}
`)
	for _, want := range []string{"sink_name=speakers", "speakers.monitor", "--disable-webgl", "--disable-reading-from-canvas", "browser-panes-" + p.ExtensionSuffix, `"name": "My Tabs"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if p.Linux(s) != s {
		t.Fatal("browser flags duplicated")
	}
	if strings.Contains(s, "--enable-unsafe-swiftshader") {
		t.Fatal("disabled WebGL profile unexpectedly enabled SwiftShader")
	}
}

func TestLinuxSoftwareWebGLSwiftShaderFlag(t *testing.T) {
	template := `const flags = ["--no-first-run", "--window-size=1440,900"];`

	// Default non-VirGL Linux guest (macOS/Windows hosts) enables software WebGL via SwiftShader.
	for _, opts := range []Options{
		{},
		{GraphicsBackend: "auto"},
		{GPUBackend: "default", GraphicsBackend: "auto"},
		{GraphicsBackend: "software"},
	} {
		p, err := New(opts)
		if err != nil {
			t.Fatalf("New(%+v): %v", opts, err)
		}
		rendered := p.Linux(template)
		if strings.Count(rendered, `"--enable-unsafe-swiftshader"`) != 1 {
			t.Fatalf("opts=%+v: expected exactly one --enable-unsafe-swiftshader, got %s", opts, rendered)
		}
		if opts.GraphicsBackend == "software" {
			for _, want := range []string{`"--use-gl=angle"`, `"--use-angle=swiftshader"`} {
				if !strings.Contains(rendered, want) {
					t.Fatalf("software backend missing %s in %s", want, rendered)
				}
			}
		}
		if p.Linux(rendered) != rendered {
			t.Fatalf("opts=%+v: rendering not idempotent", opts)
		}
	}

	// VirGL or explicit hardware backends or disabled WebGL must NOT force SwiftShader.
	for _, opts := range []Options{
		{GPUBackend: "virgl"},
		{GPUBackend: "virgl", GraphicsBackend: "opengl"},
		{GraphicsBackend: "opengl"},
		{GraphicsBackend: "vulkan"},
		{WebGL: "disabled"},
	} {
		p, err := New(opts)
		if err != nil {
			t.Fatalf("New(%+v): %v", opts, err)
		}
		rendered := p.Linux(template)
		if strings.Contains(rendered, "--enable-unsafe-swiftshader") {
			t.Fatalf("opts=%+v: unexpectedly included --enable-unsafe-swiftshader in %s", opts, rendered)
		}
	}

	// Even a directly constructed/loaded software + disabled WebGL profile must not inject SwiftShader.
	swDisabled := &Profile{Options: Options{
		Username: "alex", BrowserUsername: "web",
		DisplayWidth: 2880, DisplayHeight: 1800, BrowserWidth: 1440, BrowserHeight: 900,
		GraphicsBackend: "software", WebGL: "disabled",
	}}
	rendered := swDisabled.Linux(template)
	if strings.Contains(rendered, "--enable-unsafe-swiftshader") {
		t.Fatalf("software+disabled-webgl unexpectedly included --enable-unsafe-swiftshader in %s", rendered)
	}
	if !strings.Contains(rendered, `"--disable-webgl"`) || !strings.Contains(rendered, `"--disable-3d-apis"`) {
		t.Fatalf("software+disabled-webgl missing disable flags in %s", rendered)
	}
}

func TestLiteralOptionsDoNotChangeShellGrammar(t *testing.T) {
	p, e := New(Options{Username: "alpha", BrowserUsername: "beta", AudioDescription: "Desktop (USB)", ExtensionName: "Tab Tools"})
	if e != nil {
		t.Fatal(e)
	}
	s := p.Linux("sudo -u cage-browser true\ncat <<'PULSE'\nload-module module-null-sink sink_name=cage_output sink_properties=device.description=Cage\nPULSE\n")
	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(s)
	if b, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("invalid generated shell: %v %s", e, b)
	}
}
