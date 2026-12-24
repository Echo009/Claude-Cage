// Runs the shipped workbench and RFB client with isolated input status and a
// recording native bridge. Windows/WebView2 native acceptance remains separate.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const id = "1234567890abcdef12345678";
const instance = {
  id, label: "浏览器", generation: 1, browser_profile: true,
  browser_standalone: true, browser_only: true, running: true,
};
let available = false, activations = 0, finishHandoff, owner;
const composition = [], clipboardWrites = [];
const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", {
  onInput(instanceId, send) {
    assert.equal(instanceId, id);
    return payload => {
      const request = JSON.parse(payload.toString());
      if (request.mode !== "status") composition.push(request);
      const reply = available
        ? { available: true, context: "a".repeat(32), rect: [16, 20, 1, 24], width: 640, height: 480 }
        : { available: false };
      send(Buffer.from(JSON.stringify(reply) + "\n"));
    };
  },
});
const { browser, page, errors } = await createWorkbench({
  mockWebSockets: false,
  url: display.url,
  clientContext: { mode: "local", connection_id: "local", client_platform: "windows", server_platform: "linux", connection: { state: "disconnected" } },
  nativeRequest: request => {
    if (["clipboardWrite", "clipboardSyncWrite"].includes(request.action)) clipboardWrites.push(request);
    if (request.action === "remoteInput") {
      if (request.operation === "activate") { activations++; owner = request.owner; }
      if (request.operation === "deactivate" && request.returnFocus)
        return new Promise(resolve => { finishHandoff = resolve; });
    }
    return true;
  },
  async beforeNavigate(page, state) {
    state.status.ready = state.status.vm_running = state.status.account_desktops_supported = true;
    state.status.keyboard = state.settings.keyboard = "native";
    await page.addInitScript(() => {
      localStorage.setItem("cage.audio", JSON.stringify({ muted: true, volume: 1 }));
      Object.defineProperty(navigator, "platform", { value: "Win32" });
      window.chrome ??= {};
      window.chrome.webview = {};
      window.cageNativeIMEAvailable = true;
      window.EventSource = class extends EventTarget {
        constructor() { super(); queueMicrotask(() => this.onopen?.()); }
        close() {}
      };
    });
    await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
      supported: true, instances: [instance], accounts: [], redirects: {},
    } }));
    await page.route("**/api/claude-account-browsers", route => route.fulfill({ json: instance }));
    await page.route("**/api/desktop-instances/*/browser", route => route.fulfill({ json: { running: false } }));
    await page.route("**/api/desktop-instances/*/vnc-credentials",
      route => route.fulfill({ json: { native_input: true, display_scale: 1 } }));
  },
});
page.setDefaultTimeout(10000);
const until = async predicate => {
  for (let attempt = 0; attempt < 200; attempt++) {
    if (predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  assert.fail("expected native input request did not arrive");
};
try {
  await page.getByRole("navigation", { name: "主导航" }).getByRole("button", { name: "打开浏览器", exact: true }).click();
  const pane = page.locator("#desktop-pane-" + id);
  const canvas = pane.locator("canvas");
  const sidebar = page.getByRole("button", { name: "收起侧栏", exact: true });
  await canvas.waitFor();
  await pane.locator(".account-desktop-message").waitFor({ state: "hidden" });
  await page.evaluate(() => {
    window.handoffReplies = 0;
    const bridge = window.webkit.messageHandlers.cage;
    const post = bridge.postMessage;
    bridge.postMessage = async request => {
      const reply = await post(request);
      if (request.action === "remoteInput" && request.operation === "deactivate") window.handoffReplies++;
      return reply;
    };
  });
  for (const interruption of ["none", "shortcut", "native-command"]) {
    available = true;
    finishHandoff = undefined;
    const previousActivations = activations;
    await canvas.click({ position: { x: 50, y: 50 } });
    await until(() => activations > previousActivations);
    if (interruption === "none") {
      await page.evaluate(owner => {
        const emit = (kind, text = "") => window.dispatchEvent(new CustomEvent("cage-native-input", {
          detail: { owner, kind, text, selectionStart: text.length, selectionEnd: text.length },
        }));
        for (const char of "今天天气很好") emit("input", char);
        emit("compositionstart");
        for (const text of ["z", "zh", "zho", "zhon", "zhong", "zhongg", "zhonggu", "zhongguo"])
          emit("compositionupdate", text);
        emit("compositionend", "中国");
      }, owner);
      await until(() => composition.some(value => value.mode === "commit" && value.text === "中国"));
      assert.deepEqual(composition.map(({ mode, sequence, text }) => [mode, sequence, text]), [
        ["begin", 0, undefined], ["commit", 1, "今天天气很好"],
        ["begin", 0, undefined], ["update", 8, "zhongguo"], ["commit", 9, "中国"],
      ]);
      assert.equal(composition[0].session, composition[1].session);
      assert.notEqual(composition[1].session, composition[2].session);
      assert.equal(new Set(composition.slice(2).map(value => value.session)).size, 1);
      // Win32 resolves AltGr+Q to a WM_CHAR, even if both modifiers have
      // been down long enough for noVNC to forward the synthetic Control.
      const start = display.stats.keys.length;
      const emit = detail => page.evaluate(({ owner, detail }) =>
        window.dispatchEvent(new CustomEvent("cage-native-input", { detail: { owner, ...detail } })), { owner, detail });
      const ctrl = { key: "Control", code: "ControlLeft" }, alt = { key: "Alt", code: "AltRight" };
      await emit({ kind: "keydown", ...ctrl, ctrlKey: true });
      await emit({ kind: "keydown", ...alt, ctrlKey: true, altKey: true });
      const keys = () => display.stats.keys.slice(start);
      await until(() => keys().some(key => key.symbol === 0xffe3 && key.down));
      await emit({ kind: "input", text: "@" });
      await until(() => keys().some(key => key.symbol === 64 && !key.down));
      await emit({ kind: "keyup", key: "q", code: "KeyQ", ctrlKey: true, altKey: true });
      await emit({ kind: "keyup", ...alt, ctrlKey: true });
      await emit({ kind: "keyup", ...ctrl });
      for (const kind of ["keydown", "keyup"]) await emit({ kind, key: "Backspace", code: "Backspace" });
      await until(() => keys().some(key => key.symbol === 0xff08 && !key.down));
      const held = new Set(), typed = [];
      for (const { symbol, down } of keys()) {
        if (down && [64, 0xff08].includes(symbol)) typed.push([symbol, [...held]]);
        if (down) held.add(symbol);
        else held.delete(symbol);
      }
      assert.deepEqual(typed, [[64, []], [0xff08, []]], "AltGr text and the next Backspace must be plain keys");
      assert.equal(keys().some(key => key.symbol === 0xffea), false, "AltGr must not open the Firefox menu");
      assert.deepEqual([...held], []);
      assert.deepEqual(clipboardWrites, []);

      // Win32 sends one keydown for each repeat. Leave before the editor
      // returns keyup and check the RFB wire before WebView2 regains focus.
      const z = { kind: "keydown", key: "z", code: "KeyZ", textKey: true };
      await emit(z);
      await emit({ ...z, repeat: true });
      await emit({ ...z, repeat: true });
    }
    if (interruption === "shortcut") await page.keyboard.down("Control");
    available = false;
    await until(() => finishHandoff);
    if (interruption === "none") {
      const zEvents = () => display.stats.keys.filter(key => key.symbol === 122).map(key => Boolean(key.down));
      await until(() => zEvents().includes(false));
      assert.deepEqual(zEvents(), [true, true, true, false], "repeats follow Win32 and stop on editor handoff");
    }
    // Simulate WebView2's automatic DOM focus when the native control hides.
    await sidebar.focus();
    if (interruption === "shortcut") {
      await page.keyboard.press("o");
      await page.getByRole("dialog").waitFor();
    }
    if (interruption === "native-command")
      await page.evaluate(() => window.cageWorkbenchAction("settings"));
    const previousReplies = await page.evaluate(() => window.handoffReplies);
    finishHandoff({ returnedFocus: true });
    await page.waitForFunction(previous => window.handoffReplies > previous, previousReplies);
    assert.equal(await page.evaluate(() => document.activeElement?.classList.contains("remote-text-input")), interruption === "none",
      `${interruption}: a late reply must preserve the user's focus choice`);
    if (interruption === "shortcut") {
      assert.equal(await page.getByRole("dialog").evaluate(node => node.contains(document.activeElement)), true);
      await page.keyboard.up("Control");
      await page.keyboard.press("Escape");
      await page.getByRole("dialog").waitFor({ state: "hidden" });
    }
    if (interruption === "none") {
      available = true;
      await until(() => activations > previousActivations + 1);
      await page.keyboard.press("x");
      await until(() => display.stats.keys.some(key => key.symbol === 120 && key.down));
      await sidebar.focus();
    }
  }
  assert.deepEqual(errors, []);
  console.log(JSON.stringify({ result: "PASS", checks: ["Win32 repeats and release on handoff", "native phrase inserted once", "AltGr text without Ctrl or a lone Alt", "queued Pinyin retains latest update and commit", "temporary blur restores remote focus", "held Ctrl then O cancels a late handoff", "native workbench command cancels a late handoff"] }));
} finally {
  await browser.close();
  await display.close();
}
