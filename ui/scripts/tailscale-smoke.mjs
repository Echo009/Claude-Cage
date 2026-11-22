import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { createServer } from "vite";
import { createWorkbench } from "./workbench-fixture.mjs";

const root = fileURLToPath(new URL("..", import.meta.url));
const viewRoot = new URL("../../internal/workbench/tailnet_view/", import.meta.url);
const iconSVG = await readFile(new URL("../../internal/workbench/tailnet_icon.svg", import.meta.url));
const viewFiles = {
  "": { type: "text/html; charset=utf-8", body: await readFile(new URL("index.html", viewRoot)) },
  "index.html": { type: "text/html; charset=utf-8", body: await readFile(new URL("index.html", viewRoot)) },
  "style.css": { type: "text/css; charset=utf-8", body: await readFile(new URL("style.css", viewRoot)) },
  "app.js": { type: "text/javascript; charset=utf-8", body: await readFile(new URL("app.js", viewRoot)) },
};

const vite = await createServer({ root, configFile: `${root}/vite.config.js`, server: { host: "127.0.0.1", port: 0 } });
await vite.listen();
const url = `http://127.0.0.1:${vite.httpServer.address().port}`;

let installed = false;
let copied = "";
let tail = {
  installed: true, version: "1.104.5", enabled: false, backend: "Stopped",
  ips: [], peers: [], keys: [], forwards: [], user: "dev", ssh_port: 22,
};

function tailscaleOpenURLs() {
  const urls = ["https://login.tailscale.com/*", "http://127.0.0.1:*/*"];
  if (tail.control_url) urls.push(`${tail.control_url}/*`);
  return urls;
}

function hostToolsPayload() {
  const catalogEntry = {
    name: "tailscale",
    display_name: "Tailscale",
    version: "1.104.5",
    description: "A private network between your devices: reach their services and sign in to them over SSH.",
    permissions: ["network"],
    categories: ["network"],
    kind: "guest",
    contributes: {
      views: [{ id: "tailscale", title: "Tailscale", open_urls: tailscaleOpenURLs() }],
      uri_handlers: [],
      mcp_servers: [{ id: "node" }],
    },
    supported: true,
    installed,
  };
  const plugins = [
    { name: "commands", built_in: true, supported: true, enabled: true, loaded: false, permissions: ["commands"], tools: [] },
  ];
  if (installed) {
    plugins.push({
      name: "tailscale",
      display_name: "Tailscale",
      version: "1.104.5",
      description: catalogEntry.description,
      permissions: ["network"],
      categories: ["network"],
      kind: "guest",
      icon: true,
      supported: true,
      always: true,
      enabled: true,
      loaded: true,
      contributes: {
        views: [{ id: "tailscale", title: "Tailscale", open_urls: tailscaleOpenURLs(), url: "/plugin-views/tailscale/fixture/tailscale/" }],
        uri_handlers: [],
        mcp_servers: [{ id: "node" }],
      },
      tools: [{ name: "status" }, { name: "connect" }, { name: "set_control_url" }],
    });
  }
  return {
    available: true,
    enabled: false,
    running: false,
    platform: "darwin",
    directory: "/tmp/plugins",
    folders: [],
    plugins,
    catalog: [catalogEntry],
  };
}

try {
  const { browser, page, state, errors } = await createWorkbench({
    url,
    beforeNavigate: (_page, fixture) => { fixture.status.ready = fixture.status.vm_running = fixture.status.local_vm_storage = true; },
    nativeRequest: body => { if (body.action === "clipboardWrite") { copied = body.text; return true; } },
  });
  try {
    await page.route("**/api/host-tools/market**", route => route.fulfill({ json: { source: "", categories: ["network"], entries: [] } }));
    await page.route("**/api/host-tools/icon**", route => route.fulfill({ contentType: "image/svg+xml", body: iconSVG }));
    await page.route("**/plugin-views/tailscale/fixture/tailscale/**", route => {
      const rest = new URL(route.request().url()).pathname.replace(/^\/plugin-views\/tailscale\/fixture\/tailscale\//, "");
      const file = viewFiles[rest];
      if (!file) return route.fulfill({ status: 404, body: "not found" });
      return route.fulfill({ contentType: file.type, body: file.body });
    });
    await page.route("**/api/host-tools/call", async route => {
      const { name, arguments: args = {} } = route.request().postDataJSON();
      if (name === "connect" || name === "login") {
        const authURL = tail.control_url ? `${tail.control_url}/register/fixture` : "https://login.tailscale.com/a/fixture-login";
        tail = { ...tail, enabled: true, backend: "NeedsLogin", auth_url: authURL };
      } else if (name === "set_control_url") {
        tail = { ...tail, control_url: args.control_url || "", enabled: false, backend: "Stopped", auth_url: "" };
      } else if (name === "open_service") {
        tail = { ...tail, forwards: [{ host: args.host, port: args.port, address: "127.0.0.1:32123" }] };
      } else if (name === "add_key") {
        tail = { ...tail, keys: [...tail.keys, args.key] };
      } else if (name === "remove_key") {
        tail = { ...tail, keys: tail.keys.filter(k => k !== args.key) };
      } else if (name === "acknowledge_rename") {
        delete tail.renamed_from;
      } else if (name === "disconnect" || name === "logout") {
        tail = { ...tail, enabled: false, backend: "Stopped", ips: [], peers: [], forwards: [], auth_url: "", proxy_url: "" };
      }
      return route.fulfill({ json: { content: [{ type: "text", text: JSON.stringify(tail) }], structuredContent: tail } });
    });
    await page.route("**/api/host-tools", async route => {
      if (route.request().method() === "POST") {
        const body = route.request().postDataJSON();
        if (body.install === "tailscale") installed = true;
        if (body.remove === "tailscale") installed = false;
      }
      return route.fulfill({ json: hostToolsPayload() });
    });
    await page.route("**/api/tailscale**", route => route.fulfill({ json: tail }));

    await page.reload();

    // 1. Before installation, Tailscale must NOT appear in the main sidebar.
    await page.getByRole("button", { name: "工作台", exact: true }).waitFor();
    assert.equal(await page.getByRole("button", { name: "打开 Tailscale", exact: true }).count(), 0, "uninstalled Tailscale must not be a native sidebar button");

    // 2. Discover and install Tailscale from the Plugin Market as a bundled plugin.
    await page.getByRole("button", { name: "插件", exact: true }).click();
    await page.getByRole("button", { name: /插件市场/ }).click();
    const card = page.locator(".plugin-card-item").filter({ hasText: "Tailscale" });
    await card.waitFor();
    await card.getByRole("button", { name: "安装", exact: true }).click();
    await card.getByText("已安装", { exact: true }).waitFor();

    // 3. Return to the main sidebar: Tailscale now appears via PluginPagesNav.
    await page.getByRole("button", { name: "返回工作台侧栏", exact: true }).click();
    const sidebarEntry = page.getByRole("button", { name: "打开 Tailscale", exact: true });
    await sidebarEntry.waitFor();
    await sidebarEntry.click();

    // 4. Verify the sandboxed Tailscale plugin page inside PluginView iframe.
    const frame = page.frameLocator("iframe.plugin-view-frame");
    await frame.getByText("已断开", { exact: true }).waitFor();

    // Configure self-hosted Headscale control server and verify openUrls updates dynamically.
    await frame.getByRole("button", { name: /控制服务器/ }).click();
    await frame.getByLabel("自建控制服务器地址（HTTPS，留空为官方）").fill("https://headscale.example.com");
    await frame.getByRole("button", { name: "保存", exact: true }).click();
    await frame.getByText("✓ 已保存自建控制服务器地址", { exact: true }).waitFor();
    await frame.getByRole("button", { name: "连接并登录", exact: true }).click();
    await page.waitForFunction(() => !document.querySelector("iframe.plugin-view-frame"));
    assert.ok(state.requests.some(r => r.path === "/browser/new" && r.body.url === "https://headscale.example.com/register/fixture"));

    // Return to Tailscale page in connected state with rename notice, peer & SSH keys.
    tail = {
      ...tail,
      enabled: true, backend: "Running", tailnet: "林间私网", account: "owner@example.invalid",
      hostname: "workstation", os: "linux", ips: ["100.88.2.3"], renamed_from: "cage-workstation",
      proxy_url: "http://dev:secret@127.0.0.1:32100",
      peers: [{ name: "my-computer.test.ts.net", hostname: "my-computer", os: "macOS", ip: "100.88.2.4", online: true }],
    };
    await sidebarEntry.click();
    await frame.getByText("已连接", { exact: true }).waitFor();
    await frame.getByText("设备已改名", { exact: true }).waitFor();
    await frame.getByRole("button", { name: "知道了", exact: true }).click();
    await frame.getByText("设备已改名", { exact: true }).waitFor({ state: "hidden" });

    await frame.getByRole("button", { name: "复制地址", exact: true }).click();
    await frame.getByText("✓ 已复制这个环境的私网地址", { exact: true }).waitFor();
    assert.equal(copied, "100.88.2.3");
    await frame.getByRole("button", { name: "使用设备", exact: true }).click();
    await frame.getByLabel("服务端口").fill("8080");
    await frame.getByRole("button", { name: "创建连接地址", exact: true }).click();
    await frame.getByText("127.0.0.1:32123", { exact: true }).waitFor();
    await frame.getByRole("button", { name: "打开 HTTP 页面", exact: true }).click();
    await page.waitForFunction(() => !document.querySelector("iframe.plugin-view-frame"));
    assert.ok(state.requests.some(r => r.path === "/browser/new" && r.body.url === "http://127.0.0.1:32123/"));

    // 5. Uninstalling Tailscale removes its entry from the main sidebar.
    await page.getByRole("button", { name: "插件", exact: true }).click();
    await page.locator(".plugin-row").filter({ hasText: "Tailscale" }).click();
    await page.getByRole("button", { name: "卸载", exact: true }).click();
    await page.getByRole("dialog").getByRole("button", { name: "卸载", exact: true }).click();
    await page.getByRole("button", { name: "返回工作台侧栏", exact: true }).click();
    assert.equal(await page.getByRole("button", { name: "打开 Tailscale", exact: true }).count(), 0, "uninstalled Tailscale must disappear from the main sidebar");

    assert.deepEqual(errors, []);
    console.log("PASS: Tailscale pure-plugin lifecycle (hidden before install, install from plugin market, sandboxed view, Headscale control server, rename notice, service forward)");
  } finally {
    await browser.close();
  }
} finally {
  await vite.close();
}
