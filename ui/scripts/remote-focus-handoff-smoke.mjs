// "打开浏览器" on a Windows WebView2 shell opens the account browser. Its
// textarea, the real noVNC keyboard and RFB encoder run against an isolated
// display; the account's input relay is served here. Composition stays in the
// page (no native editor), English keys reach the guest, Chinese goes through
// the relay once, and AltGr symbols arrive as text with no modifier held while
// Ctrl+Alt shortcuts keep their keys.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const id = "1234567890abcdef12345678";
const instance = {
  id, label: "浏览器", generation: 1, url: "https://example.test/first",
  browser_profile: true, browser_standalone: true, browser_only: true, running: true,
};
const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", {
  onTabs(_id, send) {
    send(Buffer.from(JSON.stringify({ tabs: [{ id, kind: "web", title: "First site", url: instance.url }], active: id }) + "\n"));
    return () => {};
  },
  // The account's private stdin/stdout input relay: one JSON line each way.
  onInput(_id, send) {
    let pending = "";
    return payload => {
      pending += payload.toString();
      for (let end; (end = pending.indexOf("\n")) >= 0;) {
        const value = JSON.parse(pending.slice(0, end));
        pending = pending.slice(end + 1);
        if (value.mode === "status") host.statusPolls++;
        else relay.push(value);
        send(Buffer.from(JSON.stringify({ available: true, context: "a".repeat(32), rect: [16, 20, 1, 24], width: 640, height: 480 }) + "\n"));
      }
    };
  },
});
const host = { activations: 0, statusPolls: 0, clipboardWrites: [] };
const relay = [];
const { browser, page, errors } = await createWorkbench({
  mockWebSockets: false,
  url: display.url,
  clientContext: { mode: "local", connection_id: "local", client_platform: "windows", server_platform: "linux", connection: { state: "disconnected" } },
  nativeRequest: request => {
    if (request.action === "remoteInput" && request.operation === "activate") host.activations++;
    if (["clipboardWrite", "clipboardSyncWrite"].includes(request.action)) host.clipboardWrites.push(request);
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
      route => route.fulfill({ json: { native_input: true, display_scale: 1, browser_tabs: true } }));
  },
});
page.setDefaultTimeout(10000);
const until = async (predicate, message) => {
  for (let attempt = 0; attempt < 200; attempt++) {
    if (predicate()) return;
    await new Promise(resolve => setTimeout(resolve, 20));
  }
  assert.fail(message);
};
const commits = text => relay.filter(value => value.mode === "commit" && value.text === text);
const keysFrom = start => display.stats.keys.slice(start);
const balanced = keys => {
  const held = new Map();
  for (const { symbol, down } of keys) held.set(symbol, (held.get(symbol) || 0) + (down ? 1 : -1));
  return [...held.values()].every(count => count === 0);
};
// How often `symbol` was pressed, failing if any other key was held then.
const pressedAlone = (keys, symbol, label) => {
  const held = new Map();
  let presses = 0;
  for (const key of keys) {
    if (key.symbol === symbol && key.down) {
      presses++;
      assert.deepEqual([...held].filter(([, count]) => count > 0).map(([held]) => held), [], label + ": a modifier was held");
    }
    held.set(key.symbol, (held.get(key.symbol) || 0) + (key.down ? 1 : -1));
  }
  return presses;
};
try {
  await page.getByRole("navigation", { name: "主导航" }).getByRole("button", { name: "打开浏览器", exact: true }).click();
  const pane = page.locator("#desktop-pane-" + id);
  const canvas = pane.locator("canvas");
  await canvas.waitFor();
  await pane.locator(".account-desktop-message").waitFor({ state: "hidden" });
  await canvas.click({ position: { x: 50, y: 50 } });
  await until(() => host.statusPolls > 0, "caret poll did not use the input relay");
  assert.equal(host.activations, 0, "WebView2 must not focus a native editor");
  const field = pane.locator(".account-desktop-screen textarea");
  await field.focus();
  await page.keyboard.press("x");
  await until(() => display.stats.keys.some(key => key.symbol === 120 && key.down), "English key did not reach the guest");

  // The first composition after a click is inserted through the validated relay.
  await field.evaluate(node => {
    node.focus();
    node.dispatchEvent(new CompositionEvent("compositionstart"));
    node.value = "zhong";
    node.dispatchEvent(new InputEvent("input", { data: "zhong", inputType: "insertCompositionText", isComposing: true, bubbles: true }));
    node.dispatchEvent(new CompositionEvent("compositionend", { data: "中" }));
  });
  await until(() => commits("中").length > 0, "Chinese phrase was not inserted");
  assert.equal(commits("中").length, 1);

  // WebView2 can deliver a chosen phrase one character at a time.
  await field.evaluate(node => {
    node.focus();
    for (const char of "今天天气很好") {
      node.value = char;
      node.dispatchEvent(new InputEvent("input", { data: char, inputType: "insertText", bubbles: true }));
    }
  });
  await until(() => commits("今天天气很好").length > 0, "per-character phrase was not inserted");
  assert.equal(commits("今天天气很好").length, 1);
  assert.ok([..."今天天气很好"].every(char => commits(char).length === 0), "a phrase must be one insertion");

  // Queued Pinyin keeps its latest preedit and the final commit.
  await field.evaluate(node => {
    node.focus();
    node.dispatchEvent(new CompositionEvent("compositionstart"));
    for (const text of ["z", "zh", "zho", "zhon", "zhong", "zhongg", "zhonggu", "zhongguo"]) {
      node.value = text;
      node.dispatchEvent(new InputEvent("input", { data: text, inputType: "insertCompositionText", isComposing: true, bubbles: true }));
    }
    node.dispatchEvent(new CompositionEvent("compositionend", { data: "中国" }));
  });
  await until(() => commits("中国").length > 0, "Pinyin commit was not queued");
  const pinyin = relay.filter(value => value.session === commits("中国")[0].session);
  assert.equal(pinyin[0].mode, "begin");
  assert.deepEqual(pinyin.slice(-2).map(({ mode, text }) => [mode, text]), [["update", "zhongguo"], ["commit", "中国"]]);
  assert.ok(pinyin.filter(({ mode }) => mode === "update").length <= 8);
  assert.equal(commits("中国").length, 1);

  // Trusted key events through Chromium and the real noVNC keyboard.
  const cdp = await page.context().newCDPSession(page);
  const send = (type, key, code, modifiers, extra) => cdp.send("Input.dispatchKeyEvent", { type, key, code, modifiers, ...extra });
  const Alt = 1, Ctrl = 2;
  const vk = { KeyQ: 81, KeyE: 69, Digit2: 50, Digit7: 55, Period: 190, ArrowLeft: 37 };
  // Windows AltGr: a synthetic ControlLeft and AltRight with the same time,
  // then the key, which Chromium reports with ctrlKey and altKey.
  const chord = async ({ key, code, text, hold = 0, alt = "Alt" }) => {
    const now = Date.now() / 1000;
    await send("rawKeyDown", "Control", "ControlLeft", Ctrl, { windowsVirtualKeyCode: 17, location: 1, timestamp: now });
    await send("rawKeyDown", alt, "AltRight", Ctrl | Alt, { windowsVirtualKeyCode: 18, location: 2, timestamp: now });
    if (hold) await page.waitForTimeout(hold);
    await send(text ? "keyDown" : "rawKeyDown", key, code, Ctrl | Alt, { windowsVirtualKeyCode: vk[code], ...(text && { text, unmodifiedText: text }) });
    await send("keyUp", key, code, Ctrl | Alt, { windowsVirtualKeyCode: vk[code] });
    await send("keyUp", alt, "AltRight", Ctrl, { windowsVirtualKeyCode: 18, location: 2 });
    await send("keyUp", "Control", "ControlLeft", 0, { windowsVirtualKeyCode: 17, location: 1 });
    // noVNC sends a Control it held back for AltGr detection after 100 ms.
    await page.waitForTimeout(200);
  };
  await field.focus();
  // Typed quickly and with AltGr held past noVNC's Control timer (account
  // ASCII is sent as keys, so no modifier may be down at that moment).
  for (const [alt, hold, key, code, symbol] of [
    ["Alt", 0, "@", "KeyQ", 0x40], ["Alt", 150, "@", "KeyQ", 0x40],
    ["AltGraph", 0, "@", "KeyQ", 0x40], ["Alt", 150, "{", "Digit7", 0x7b], ["Alt", 0, "@", "Digit2", 0x40],
  ]) {
    const label = `AltGr(${alt}, ${hold} ms)+${code}`;
    const start = display.stats.keys.length;
    await chord({ alt, hold, key, code, text: key });
    const keys = keysFrom(start);
    assert.equal(pressedAlone(keys, symbol, label), 1, label + " must type the symbol once");
    assert.ok(!keys.some(({ symbol: sym }) => sym === 0xffe9 || sym === 0xffea), label + " sent Alt");
    assert.ok(balanced(keys), label + " left a key held");
  }
  assert.equal(await field.evaluate(node => node.value), "", "the textarea must not keep a second symbol");
  let start = display.stats.keys.length;
  await chord({ key: "€", code: "KeyE", text: "€" });
  await until(() => commits("€").length > 0, "AltGr+E did not insert €");
  assert.equal(commits("€").length, 1);
  assert.ok(balanced(keysFrom(start)));

  // Ctrl+right Alt with keys that produce no layout text stays a shortcut.
  for (const [key, code, symbol, text] of [["ArrowLeft", "ArrowLeft", 0xff51], ["q", "KeyQ", 0x71, "q"], [".", "Period", 0x2e, "."]]) {
    start = display.stats.keys.length;
    const relayed = relay.length;
    await chord({ key, code, text });
    const keys = keysFrom(start);
    const pressed = keys.filter(({ down }) => down).map(({ symbol: sym }) => sym);
    assert.deepEqual(pressed.slice(0, 2).sort((a, b) => a - b), [0xffe3, 0xffea], `Ctrl+Alt+${key} lost a modifier`);
    assert.deepEqual(pressed.slice(2), [symbol], `Ctrl+Alt+${key}`);
    assert.ok(balanced(keys), `Ctrl+Alt+${key} left a key held`);
    assert.equal(relay.length, relayed, `Ctrl+Alt+${key} must not insert text`);
  }

  await field.focus();
  await page.keyboard.press("Control+l");
  await pane.locator(".address-bar input:focus").waitFor();
  assert.equal(host.activations, 0);
  assert.deepEqual(host.clipboardWrites, [], "account input must not use the clipboard");
  assert.deepEqual(errors, []);
  console.log(JSON.stringify({
    result: "PASS",
    checks: [
      "account browser caret uses the input relay, not a native editor",
      "English key reaches the guest",
      "Chinese phrase is inserted once",
      "per-character phrase is one insertion",
      "queued Pinyin retains latest update and commit",
      "AltGr KeyQ @, Digit7 { and Digit2 @ are typed once with no modifier held, quick or held",
      "AltGr € is inserted once",
      "Ctrl+right Alt+ArrowLeft, q and . keep Control, Alt and the key",
      "Ctrl+L focuses the address bar",
    ],
  }));
} finally {
  await browser.close();
  await display.close();
}
