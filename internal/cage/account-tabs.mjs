// One controller per display. Only the opener (stdin) can start Firefox.
// The private viewer socket exposes tab commands, never the BiDi transport.
import { spawn, execFile } from "node:child_process";
import { chmod, unlink } from "node:fs/promises";
import { createServer } from "node:net";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { promisify } from "node:util";
import { defaultBrowserExecutable } from "./browser-launch.mjs";
import { Firefox, hideFirefoxBars } from "./firefox.mjs";
import { isClaudeSignIn, magicLinkPage } from "./browser-login.mjs";

const only = process.argv[2] === "browser";
const profile = join(process.env.HOME, ".mozilla/firefox/default");
const socket = join(process.env.XDG_RUNTIME_DIR, "tabs.sock");
const display = Number(/^:(\d+)$/.exec(process.env.DISPLAY)?.[1]);
if (!Number.isInteger(display) || display >= 100) throw new Error("Invalid display");
const viewers = new Set();
const run = promisify(execFile);
let browser, active, timer, watch, closing, queue = Promise.resolve();
let foreground = only;
let focusChange = 0;
let minimized;

function schedule(fn, fail) {
  queue = queue.then(fn).catch(fail);
}

function send(client, data) {
  if (client.writableLength > 1024 * 1024) return client.destroy();
  client.write(JSON.stringify(data) + "\n");
}

function tabView(tab) {
  const url = tab.url || "";
  const auth = magicLinkPage(url) || isClaudeSignIn(url) || /[?#]/.test(url) && /^https?:\/\/(localhost|127\.0\.0\.1|\[::1\])[:/]/i.test(url);
  const safe = auth ? url.split(/[?#]/, 1)[0] : /^(https?:|about:)/.test(url) ? url : "";
  return { id: tab.targetId, kind: "web", url: safe, title: auth ? "Claude" : tab.title?.slice(0, 160), login: !!auth };
}

async function snapshot() {
  if (!viewers.size) return;
  const current = browser;
  let data = { tabs: [] };
  if (current && foreground) {
    const tree = await current.tree();
    const tabs = await Promise.all(tree.map(item => current.info(item)));
    if (current !== browser || !foreground) return;
    // Firefox does not expose document.visibilityState on privileged pages.
    // A provisional context can disappear before the actual tab is reported.
    // Never fall back to a web page Firefox explicitly marked as hidden.
    const visible = tabs.filter(tab => tab.visible);
    const candidates = visible.length ? visible : tabs.filter(tab => tab.visible !== false);
    const selected = candidates.find(tab => tab.targetId === active) || candidates.at(-1);
    if (!selected && tabs.length) return;
    if (selected) {
      active = selected.targetId;
      data = { tabs: tabs.map(tabView), active, back: selected.back, forward: selected.forward };
    }
  }
  for (const client of viewers) send(client, data);
}

function refresh() {
  if (timer || !viewers.size || closing) return;
  // Coalesce page and subframe events while an earlier command runs.
  timer = setTimeout(() => {
    schedule(async () => {
      timer = null;
      await snapshot();
    }, () => {});
  }, 40);
}

async function updateFocus() {
  if (!browser) return;
  const change = ++focusChange;
  const { stdout } = await run("xdotool", ["getactivewindow", "getwindowpid"]).catch(() => ({ stdout: "" }));
  if (change !== focusChange) return;
  foreground = Number(stdout) === browser?.process.pid;
  refresh();
}

function address(raw) {
  if (raw === pages.new || raw === "about:blank") return raw;
  if (typeof raw !== "string" || raw.length > 8192) throw new Error();
  const url = new URL(raw);
  if (!["http:", "https:"].includes(url.protocol) || url.username || url.password) throw new Error();
  return url.href;
}

// Firefox rejects BiDi navigation to privileged pages. Forward only fixed
// built-in destinations via the profile's private D-Bus session. User URLs,
// including authorization links, must never appear on a command line.
const pages = {
  new: "about:newtab", extensions: "about:addons", privacy: "about:preferences#privacy",
  general: "about:preferences", downloads: "about:downloads",
};

async function openBuiltin(action) {
  await run(defaultBrowserExecutable, ["--profile", profile, "--new-tab", pages[action]], { timeout: 5000 });
  refresh();
}

async function open(raw) {
  const url = raw && address(raw);
  if (!browser) {
    await hideFirefoxBars(profile);
    const current = await Firefox.start(defaultBrowserExecutable, ["--profile", profile, pages.new],
      process.env, undefined, 18530 + display);
    browser = current;
    current.closed.then(() => {
      if (current !== browser) return;
      browser = null;
      minimized = null;
      if (only) void shutdown();
      else refresh();
    });
    current.onSignal = (method, p) => {
      if (method === "browsingContext.contextCreated" && p.parent === null) active = p.context;
      if (method.startsWith("browsingContext.")) refresh();
    };
    active = (await current.tree())[0]?.targetId;
    if (url && url !== pages.new) await current.send("Page.navigate", { url }, active);
  } else if (url === pages.new) {
    return openBuiltin("new");
  } else if (url) {
    const { targetId } = await browser.send("Target.createTarget");
    active = targetId;
    await browser.send("Page.navigate", { url }, active);
  }
  if (active) await browser.send("Target.activateTarget", { targetId: active });
  if (!only) {
    if (minimized) {
      await run("xdotool", ["windowactivate", minimized]);
      minimized = null;
    } else {
      await run("xdotool", ["search", "--onlyvisible", "--pid", String(browser.process.pid),
        "--class", "firefox", "windowactivate"]).catch(() => {});
    }
    await updateFocus().catch(() => {});
  }
  refresh();
}

async function command({ action, id, url }) {
  if (!browser || !foreground) throw new Error();
  if (action === "new") return open(url || pages.new);
  if (action === "desktop" && !only) {
    const { stdout } = await run("xdotool", ["getactivewindow"]);
    const window = stdout.trim();
    const pid = await run("xdotool", ["getwindowpid", window]);
    if (Number(pid.stdout) !== browser.process.pid) return;
    await run("xdotool", ["windowminimize", window]);
    minimized = window;
    return;
  }
  const tab = (await browser.tree()).find(item => item.targetId === id);
  if (!tab) throw new Error();
  // A delayed first frame must not replace a login or a user navigation.
  if (action === "home" && (tab.url !== pages.new || id !== active)) return;
  if (Object.hasOwn(pages, action)) return openBuiltin(action);
  switch (action) {
    case "select":
      await browser.send("Target.activateTarget", { targetId: id });
      active = id;
      break;
    case "close":
      if ((await browser.tree()).length === 1) {
        if (!only) return browser.close();
        await openBuiltin("new");
      }
      await browser.send("Target.closeTarget", { targetId: id });
      break;
    case "home":
    case "navigate": await browser.send("Page.navigate", { url: address(url) }, id); break;
    case "reload": await browser.send("Page.reload", {}, id); break;
    case "back":
    case "forward":
      await browser.send("Page.navigateToHistoryEntry", { entryId: action === "back" ? -1 : 1 }, id);
      break;
    default: throw new Error();
  }
  refresh();
}

const server = createServer(client => {
  viewers.add(client);
  client.on("error", () => client.destroy());
  client.on("close", () => viewers.delete(client));
  client.setEncoding("utf8");
  let buffer = "";
  client.on("data", chunk => {
    buffer += chunk;
    if (buffer.length > 65536) return client.destroy();
    const lines = buffer.split("\n");
    buffer = lines.pop();
    for (const line of lines) schedule(() => command(JSON.parse(line)), () => {
      send(client, { error: true });
      refresh();
    });
  });
  refresh();
});
async function shutdown() {
  if (closing) return;
  closing = true;
  watch?.kill();
  server.close();
  for (const client of viewers) client.destroy();
  await browser?.close();
  process.exit(0);
}
await unlink(socket).catch(error => { if (error.code !== "ENOENT") throw error; });
server.listen(socket, async () => chmod(socket, 0o600));
if (!only) {
  watch = spawn("xprop", ["-root", "-spy", "_NET_ACTIVE_WINDOW"], { stdio: ["ignore","pipe","ignore"] });
  watch.stdout.on("data", () => updateFocus().catch(() => {}));
}
process.on("SIGTERM", shutdown);
const input = createInterface({ input: process.stdin });
input.on("line", line => schedule(async () => {
  await open(JSON.parse(line));
  process.stdout.write("1\n");
}, () => process.stdout.write("0\n")));
input.on("close", shutdown);
