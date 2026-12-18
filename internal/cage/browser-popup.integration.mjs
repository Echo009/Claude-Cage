import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdir, writeFile } from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";
import test from "node:test";

const token = "local-popup-regression-fixture"; // Public fixture value, not a user credential.
const delay = milliseconds => new Promise(resolve => setTimeout(resolve, milliseconds));

async function until(callback) {
  const deadline = Date.now() + 30000;
  let last;
  while (Date.now() < deadline) {
    try { const result = await callback(); if (result) return result; }
    catch (error) { last = error; }
    await delay(50);
  }
  throw last ?? new Error("Linux popup state did not settle");
}

async function inner() {
  // This process and the unchanged production agent share a new network
  // namespace: only synthetic loopback pages are reachable, never a user tab.
  const close = new Map();
  const fixture = http.createServer((request, response) => {
    const url = new URL(request.url, "http://localhost");
    if (url.pathname.startsWith("/signal/")) {
      response.setHeader("Content-Type", "application/json");
      // Avoid timer polling in hidden Firefox windows.
      close.set(url.pathname.slice(8), () => response.end("true"));
      return;
    }
    response.setHeader("Content-Type", "text/html");
    if (url.pathname === "/viewport") {
      response.end(`<!doctype html><script>
        document.title = JSON.stringify({ phase: location.search.slice(1), display: screen.height, content: innerHeight });
      </script>`);
      return;
    }
    const id = url.pathname.split("/").at(-1);
    const script = url.pathname.startsWith("/opener/")
      ? `window.open('/popup/${id}', '', 'popup,width=500,height=400');`
      : url.pathname.startsWith("/popup/")
        ? `fetch('/signal/${id}').then(() => window.close());`
        : "";
    response.end(`<!doctype html><title>${url.pathname}</title><h1>${url.pathname}</h1><script>${script}</script>`);
  });
  await new Promise(resolve => fixture.listen(0, "127.0.0.1", resolve));
  const origin = `http://127.0.0.1:${fixture.address().port}`;
  await writeFile("/etc/workbench/browser-control.json", JSON.stringify({ token }), { flag: "wx" });
  await writeFile("/home/cage-browser/homepage.json", JSON.stringify({ url: origin + "/older" }), { flag: "wx" });
  // The fixture has no user gesture. Allow its scripted popups only in
  // this disposable profile. The production preferences remain unchanged.
  const profile = "/home/cage-browser/.mozilla/firefox/default";
  await mkdir(profile, { recursive: true });
  // Keep the native bars expanded even in fullscreen so auto-hide cannot
  // mask a missing workbench stylesheet (as when hovering at the top edge).
  await writeFile(profile + "/prefs.js", [
    'user_pref("dom.disable_open_during_load", false);',
    'user_pref("browser.fullscreen.autohide", false);',
    "",
  ].join("\n"), { flag: "wx" });
  const { DatabaseSync } = await import("node:sqlite");
  const legacy = "/home/cage-browser/profile/Default";
  await mkdir(legacy, { recursive: true });
  const db = new DatabaseSync(legacy + "/History");
  db.exec("CREATE TABLE urls(url TEXT,title TEXT,visit_count INTEGER,last_visit_time INTEGER,hidden INTEGER)");
  db.exec("INSERT INTO urls VALUES ('https://example.org/legacy','Legacy visit',2,13344473600000000,0)");
  db.close();
  const agent = spawn(process.execPath, [new URL("./browser-agent.mjs", import.meta.url).pathname], { stdio: ["ignore", "pipe", "pipe"] });
  let log = "";
  for (const stream of [agent.stdout, agent.stderr]) stream.on("data", chunk => { log = (log + chunk).slice(-12000); });
  const call = async (route, input, method = "POST") => {
    const response = await fetch("http://127.0.0.1:18500/" + route, {
      method, headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
      ...(method === "GET" ? {} : { body: JSON.stringify(input ?? {}) }), signal: AbortSignal.timeout(5000),
    });
    const value = await response.json();
    if (!response.ok) throw new Error(value.error || "Controller request failed");
    return value;
  };
  const state = () => call("tabs", undefined, "GET");
  try {
    const initial = await until(state);
    const first = initial.tabs[0].id;
    const history = await call("history", { mode: "list", query: "Legacy visit" });
    assert.equal(history.items[0]?.url, "https://example.org/legacy");
    const info = await call("info");
    assert.match(info.product, /^Firefox\//);
    console.log(`Linux actual browser-agent: ${info.product}; Node ${process.version}; ${os.release()}`);
    async function checkViewport(phase) {
      const url = origin + "/viewport?" + phase;
      await call("navigate", { id: first, url });
      const { display, content } = await until(async () => {
        const current = await state();
        const tab = current.tabs.find(t => t.id === first);
        if (current.active !== first || tab?.url !== url || !tab.title.startsWith("{")) return false;
        const measurement = JSON.parse(tab.title);
        return measurement.phase === phase && measurement;
      });
      assert.ok(display > 0);
      assert.equal(content, display, phase + ": Firefox toolbars must not occupy space below the workbench toolbar");
      console.log(`PASS Firefox ${phase}: page fills all ${display} pixels of the guest display`);
    }
    await checkViewport("startup");
    for (const mode of ["opener", "missing", "background"]) {
      const opener = await call("new", { url: origin + "/page/" + mode });
      const unrelated = await call("new", { url: origin + "/unrelated/" + mode });
      await call("activate", { id: opener.id });
      await call("navigate", { id: opener.id, url: origin + "/opener/" + mode });
      const popup = await until(async () => {
        const current = await state();
        return current.tabs.find(tab => tab.url === origin + "/popup/" + mode && current.active === tab.id);
      });
      if (mode === "missing") {
        await call("close", { id: opener.id });
        assert.equal((await state()).active, popup.id);
      }
      if (mode === "background") await call("activate", { id: unrelated.id });
      (await until(() => close.get(mode)))(); // The real popup executes window.close(), not /close.
      const after = await until(async () => {
        const current = await state();
        return !current.tabs.some(tab => tab.id === popup.id) && current;
      });
      assert.equal(after.active, mode === "opener" ? opener.id : mode === "missing" ? first : unrelated.id);
      console.log(`PASS Linux ${mode}: real window.open/window.close, controller active target verified`);
    }
    await call("activate", { id: first });
    await checkViewport("reactivated");
  } catch (error) {
    console.error(log);
    throw error;
  } finally {
    if (agent.exitCode === null && agent.signalCode === null) {
      const exited = once(agent, "exit");
      const timer = setTimeout(() => agent.kill("SIGKILL"), 5000);
      agent.kill("SIGTERM");
      try { await exited; } finally { clearTimeout(timer); }
    }
    fixture.closeAllConnections();
    await new Promise(resolve => fixture.close(resolve));
  }
}

test("Linux Firefox keeps a single toolbar and restores the right tab after popups", {
  skip: process.env.CAGE_POPUP_FIXTURE !== "1", timeout: 120000,
}, async () => {
  assert.equal(process.platform, "linux");
  assert.ok(process.env.DISPLAY, "Run this headed test under xvfb-run");
  assert.deepEqual(Object.keys(os.networkInterfaces()), ["lo"], "requires a loopback-only network namespace");
  const wm = spawn("openbox", ["--sm-disable"], { stdio: "ignore" });
  try {
    await inner();
  } finally {
    wm.kill();
  }
});
