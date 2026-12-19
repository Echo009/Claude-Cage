import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { webcrypto } from "node:crypto";
import { translate } from "./message-catalog.mjs";
import { shortcutKey } from "./platform.mjs";
import { caretPollDelay, caretPollFast, caretFreshFor } from "./caret-poll.mjs";
const source = readFileSync(
  new URL("./remote-input.js", import.meta.url),
  "utf8",
)
  .replace(/^import[\s\S]*?;\n/gm, "")
  .replace("export function installRemoteInput", "function installRemoteInput");
function fixture(native = false, browserComposition = false, options = {}) {
  const doc = new EventTarget(),
    win = new EventTarget(),
    canvas = {},
    local = {},
    keys = [],
    pastes = [],
    texts = [],
    compositions = [],
    copyContexts = [],
    writes = [],
    statuses = [];
  let reads = 0,
    mode = "mac",
    currentTabId = "tab-1",
    systemClipboard = true;
  doc.activeElement = canvas;
  doc.hasFocus = () => true;
  doc.body = { append() {} };
  const target = Object.assign(new EventTarget(), {
    isConnected: true,
    value: "",
    style: {},
    classList: { add() {}, remove() {} },
    setAttribute() {},
    focus() {
      doc.activeElement = this;
    },
    remove() {},
  });
  const previews = [];
  doc.createElement = tag => {
    if (tag === "textarea") return target;
    const element = { style: {}, setAttribute() {}, remove() { this.removed = true; } };
    previews.push(element);
    return element;
  };
  win.innerWidth = 1280;
  win.innerHeight = 800;
  const rfb = new EventTarget();
  // With options.novnc, keys that pass the input layer are held and sent the
  // way noVNC's keyboard does, on the same list as the input layer's keys.
  const novncHeld = new Map();
  rfb.setKeyboardTarget = (element) => {
    rfb.target = element;
    return options.novnc ? (code) => {
      if (!novncHeld.has(code)) return null;
      const sym = novncHeld.get(code);
      novncHeld.delete(code);
      keys.push([sym, code, false]);
      return sym;
    } : undefined;
  };
  rfb.events = rfb;
  rfb.sendKey = (...args) => keys.push(args);
  rfb.runKeyAction = action => Promise.resolve().then(() => action(rfb.sendKey));
  rfb.focus = () => {
    doc.activeElement = rfb.target || canvas;
  };
  rfb.pasteText = (text) => {
    pastes.push(text);
    return Promise.resolve();
  };
  const context = {
    document: doc,
    window: win,
    setTimeout: options.setTimeout || setTimeout,
    clearTimeout: options.clearTimeout || clearTimeout,
    Date: options.Date || Date,
    caretPollDelay,
    caretPollFast,
    caretFreshFor,
    translate,
    shortcutKey,
    Promise,
    Map,
    Set,
    console,
    crypto: webcrypto,
    TextEncoder,
    Blob,
    KeyboardEvent: class extends Event {
      constructor(type, { bubbles, cancelable, ...init }) { super(type, { bubbles, cancelable }); Object.assign(this, init); }
    },
    Uint8Array,
    atob,
    ClipboardItem: class { constructor(values) { this.values = values; } },
    navigator: { clipboard: { write: async values => writes.push(values) } },
    api: options.api || (async () => { throw new Error("unexpected API request"); }),
    native: options.native || (async (operation, value) => {
      if (operation === "clipboardRevision") return 1;
      if (operation === "clipboardSyncWrite") { writes.push(value.text || value.png); return { revision: 2 }; }
      return true;
    }),
    readClipboardContent: async () => {
      reads++;
      options.onRead?.();
      return { text: "中文🙂" };
    },
    transferFiles: (data) => Array.from(data?.files || []),
    hasFiles: (data) => Array.from(data?.types || []).includes("Files"),
    imagePayload: async () => ({ png: "fixture-image" }),
    writeClipboard: async (text) => writes.push(text),
    nativeAvailable: () => native,
    getKeycode: (e) => e.code,
    getKeysym: (e) =>
      ({ Shift: e.code === "ShiftRight" ? 0xffe2 : 0xffe1, Control: 0xffe3, Alt: 0xffe9, AltGraph: 0xfe03, Meta: 0xffeb, Enter: 0xff0d,
        ArrowLeft: 0xff51, ArrowRight: 0xff53, Backspace: 0xff08, Delete: 0xffff })[e.key] ??
      (e.key.length === 1 ? e.key.codePointAt(0) : null),
    Keysyms: {
      lookup: (codepoint) =>
        codepoint <= 255 ? codepoint : 0x01000000 | codepoint,
    },
  };
  const install = vm.runInNewContext(source + "\ninstallRemoteInput;", context);
  const container = Object.assign(new EventTarget(), {
      querySelector: () => options.surface || null,
      contains: (element) => element === canvas || element === target,
      append() {},
      getBoundingClientRect: () => ({ left: 0, top: 0 }),
    });
  const controller = install(
    rfb,
    container,
    {
      mode: () => mode,
      systemClipboard: () => systemClipboard,
      clipboardActive: options.clipboardActive,
      syncClipboard: options.syncClipboard,
      preparePaste: options.preparePaste,
      copyText: options.copyText,
      onStatus: (t) => statuses.push(t),
      onFallback: options.onFallback || (() => {}),
      isActive: options.isActive || (() => true),
      setCopyContext: async (context, valid) => { if (valid()) copyContexts.push(context); },
      insertText: options.insertText || (async (text) => {
        texts.push(text);
      }),
      insertComposition: browserComposition ? async (id, value) => {
        if (id !== currentTabId) throw new Error("Input target changed");
        compositions.push({ id, ...value });
        return options.compositionResult?.();
      } : null,
      tabId: () => currentTabId,
      caretRect: options.caretRect || (browserComposition ? async () => ({
        available: true, context: "a".repeat(32), rect: [240, 120, 0, 24],
      }) : null),
      pasteContent: async (content) => {
        const value = await content;
        if (rfb.target) pastes.push(value.png || value.text);
      },
    },
  );
  if (options.novnc) {
    doc.addEventListener("keydown", (event) => {
      if (novncHeld.has(event.code)) return;
      const sym = context.getKeysym(event);
      novncHeld.set(event.code, sym);
      keys.push([sym, event.code, true]);
    });
    doc.addEventListener("keyup", (event) => {
      if (!novncHeld.has(event.code)) return;
      keys.push([novncHeld.get(event.code), event.code, false]);
      novncHeld.delete(event.code);
    });
  }
  const key = (type, key, code, { timeStamp, ...extra } = {}) => {
    const event = new Event(type, { cancelable: true });
    // Event.timeStamp is read-only; AltGr detection compares key times.
    if (timeStamp !== undefined) Object.defineProperty(event, "timeStamp", { value: timeStamp });
    Object.assign(event, {
      key,
      code,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      ...extra,
    });
    doc.dispatchEvent(event);
    return event;
  };
  return {
    container,
    doc,
    win,
    rfb,
    keys,
    pastes,
    texts,
    compositions,
    copyContexts,
    writes,
    statuses,
    previews,
    armCopy: () => {
      const event = new Event("pointerdown");
      Object.defineProperty(event, "isTrusted", { value: true });
      Object.assign(event, { button: 0, clientX: 20, clientY: 20 });
      container.dispatchEvent(event);
      return copyContexts.at(-1);
    },
    controller,
    key,
    local,
    target,
    setMode: (value) => {
      mode = value;
    },
    setSystemClipboard: value => { systemClipboard = value; },
    setTabId: (value) => {
      currentTabId = value;
    },
    reads: () => reads,
  };
}
{
  test("Shift+Enter restores a modifier missed during focus changes", () => {
    const f = fixture();
    try {
      assert.equal(f.key("keydown", "Enter", "Enter", { shiftKey: true }).defaultPrevented, true);
      f.key("keyup", "Enter", "Enter", { shiftKey: true });
      assert.deepEqual(f.keys, [
        [0xffe1, "ShiftLeft", true], [0xff0d, "Enter", true],
        [0xff0d, "Enter", false], [0xffe1, "ShiftLeft", false],
      ]);
      f.keys.length = 0;
      f.key("keydown", "Enter", "Enter", { shiftKey: true, isComposing: true });
      assert.deepEqual(f.keys, [], "IME confirmation must not insert a newline");
    } finally { f.controller.dispose(); }
  });
  for (const code of ["ShiftLeft", "ShiftRight"]) {
    test(`Shift+Enter keeps held ${code} until its release`, () => {
      const f = fixture();
      try {
        const sym = code === "ShiftRight" ? 0xffe2 : 0xffe1;
        f.key("keydown", "Shift", code, { shiftKey: true });
        f.key("keydown", "Enter", "Enter", { shiftKey: true });
        f.key("keyup", "Enter", "Enter", { shiftKey: true });
        assert.ok(!f.keys.some(([key, , down]) => key === sym && !down));
        f.key("keyup", "Shift", code);
        assert.deepEqual(f.keys.at(-1), [sym, code, false]);
        f.keys.length = 0;
        f.win.dispatchEvent(new Event("blur"));
        assert.deepEqual(f.keys, [], "released Shift must not remain held remotely");
      } finally { f.controller.dispose(); }
    });
  }
}

test("Mac find and redo preserve the Linux Ctrl/Shift chord", () => {
  const f = fixture();
  try {
    assert.equal(
      f.key("keydown", "f", "KeyF", { metaKey: true }).defaultPrevented,
      true,
    );
    assert.deepEqual(
      f.keys.map((k) => [k[0], k[2]]),
      [
        [0xffe3, true],
        [102, true],
        [102, false],
        [0xffe3, false],
      ],
    );
    f.keys.length = 0;
    f.key("keydown", "\0", "KeyZ", { metaKey: true, shiftKey: true });
    assert.deepEqual(
      f.keys.map((k) => [k[0], k[2]]),
      [
        [0xffe3, true],
        [0xffe1, true],
        [90, true],
        [90, false],
        [0xffe1, false],
        [0xffe3, false],
      ],
    );
  } finally {
    f.controller.dispose();
  }
});

test("a private browser clipboard uses its surface path while OS sharing is active", async () => {
  const order = [];
  const f = fixture(true, false, {
    preparePaste: () => { order.push("prepare"); return { dispose() { order.push("dispose"); } }; },
    onRead: () => order.push("read"),
  });
  f.setSystemClipboard(false);
  f.win.cageSharedClipboardActive = true;
  try {
    await f.controller.readAndPaste();
    assert.equal(f.reads(), 1);
    assert.deepEqual(order, ["prepare", "read", "dispose"]);
    f.doc.visibilityState = "visible";
    const context = f.armCopy();
    await f.controller.receiveCopy({ id: "tab-1", text: "private browser copy", context });
    assert.deepEqual(f.writes, ["private browser copy"]);
  } finally { f.controller.dispose(); }
});

test("a desktop uses its scoped clipboard and preserves held Control during paste", async () => {
  let synced = 0;
  const f = fixture(true, false, { clipboardActive: () => true, syncClipboard: async () => { synced++; } });
  try {
    f.key("keydown", "Control", "ControlLeft", { ctrlKey: true });
    await f.controller.readAndPaste();
    assert.equal(synced, 1);
    assert.equal(f.reads(), 0);
    assert.ok(!f.keys.some(([sym, , down]) => sym === 0xffe3 && down === false));
  } finally { f.controller.dispose(); }
});

test("browser paste synchronizes the clipboard on the Russian keyboard layout", async () => {
  let synced = 0;
  const f = fixture(true, false, {
    clipboardActive: () => true,
    syncClipboard: async () => { synced++; },
  });
  try {
    f.setMode("native");
    const event = f.key("keydown", "М", "KeyV", { ctrlKey: true, shiftKey: true });
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(synced, 1);
    assert.equal(event.defaultPrevented, true);
    assert.ok(f.keys.some(([sym, code, down]) => sym === 0x76 && code === "KeyV" && down));
  } finally { f.controller.dispose(); }
});

test("web workbench reads the clipboard for non-Latin paste without a native bridge", async () => {
  const f = fixture(false);
  try {
    const e = f.key("keydown", "м", "KeyV", {ctrlKey:true});
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(e.defaultPrevented, true);
    assert.equal(f.reads(), 1);
    assert.deepEqual(f.pastes, ["中文🙂"]);
  } finally { f.controller.dispose(); }
});

test("browser paste keeps Shift after clipboard synchronization", async () => {
  let finishSync;
  const sync = new Promise(resolve => { finishSync = resolve; });
  const f = fixture(true, false, {
    clipboardActive: () => true,
    syncClipboard: () => sync,
  });
  try {
    f.setMode("native");
    f.key("keydown", "Shift", "ShiftLeft", { shiftKey: true });
    f.key("keydown", "V", "KeyV", { ctrlKey: true, shiftKey: true });
    f.key("keyup", "Shift", "ShiftLeft");
    finishSync();
    await new Promise(resolve => setImmediate(resolve));
    const pasteIndex = f.keys.findIndex(([sym, code, down]) => sym === 0x76 && code === "KeyV" && down);
    assert.ok(pasteIndex > 0);
    const shifts = f.keys.slice(0, pasteIndex).filter(([, code]) => code === "ShiftLeft");
    assert.deepEqual(shifts.at(-1), [0xffe1, "ShiftLeft", true]);
    assert.ok(f.keys.slice(pasteIndex).some(([, code, down]) => code === "ShiftLeft" && !down));
  } finally { f.controller.dispose(); }
});

test("the browser handles Ctrl+C and Ctrl+X on the Russian keyboard layout", () => {
  const f = fixture(true, false, { clipboardActive: () => true });
  try {
    f.setMode("native");
    for (const [cyrillic, code, expected] of [["с", "KeyC", 0x63], ["ч", "KeyX", 0x78]]) {
      const event = f.key("keydown", cyrillic, code, { ctrlKey: true });
      assert.equal(event.defaultPrevented, true);
      assert.ok(f.keys.some(([sym, physical, down]) => sym === expected && physical === code && down));
      f.key("keyup", cyrillic, code);
    }
    const beforeAltGr = f.keys.length;
    f.key("keydown", "с", "KeyC", { ctrlKey: true, altKey: true });
    assert.equal(f.keys.length, beforeAltGr, "AltGr must not send a guest copy chord");
  } finally { f.controller.dispose(); }
});

test("shared clipboard input skips fallback copy setup and resumes it after disconnect", async () => {
  const nativeCalls = [];
  const f = fixture(true, false, {
    native: async operation => { nativeCalls.push(operation); return 1; },
  });
  try {
    const beforeSharing = f.armCopy();
    assert.ok(beforeSharing);
    f.win.cageSharedClipboardActive = true;
    nativeCalls.length = 0;
    f.armCopy();
    for (const [key, code] of [[" ", "Space"], ["Enter", "Enter"], ["Tab", "Tab"]]) {
      f.key("keydown", key, code, { cageNativeInput: true });
    }
    assert.deepEqual(nativeCalls, []);
    assert.deepEqual(f.copyContexts, [beforeSharing]);
    f.win.cageSharedClipboardActive = false;
    await f.controller.receiveCopy({ id: "tab-1", text: "obsolete", context: beforeSharing });
    assert.deepEqual(nativeCalls, []);
    assert.notEqual(f.armCopy(), beforeSharing);
    assert.deepEqual(nativeCalls, ["clipboardRevision"]);
  } finally { f.controller.dispose(); }
});

function inputEvent(f, type, properties = {}) {
  const event = new Event(type, { cancelable: true });
  Object.assign(event, properties);
  f.target.dispatchEvent(event);
  return event;
}

test("host IME receives composition keys and sends only committed Unicode in order", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    assert.equal(f.doc.activeElement, f.target);
    assert.equal(
      f.key("keydown", "Process", "KeyN", { keyCode: 229 }).defaultPrevented,
      false,
    );
    inputEvent(f, "compositionstart");
    f.target.value = "nihao";
    inputEvent(f, "input", {
      data: "nihao",
      isComposing: true,
      inputType: "insertCompositionText",
    });
    assert.equal(
      f.key("keydown", " ", "Space", { isComposing: true }).defaultPrevented,
      false,
    );
    assert.deepEqual(f.keys, []);
    inputEvent(f, "compositionend", { data: "你好🙂" });
    // Safari sends a final input after compositionend; Chromium sends it before.
    f.target.value = "你好🙂";
    inputEvent(f, "input", {
      data: "你好🙂",
      inputType: "insertFromComposition",
    });
    assert.deepEqual(f.keys, []);
    assert.equal(f.target.value, "");
    assert.deepEqual(f.texts, ["你好🙂"]);
    assert.equal(f.reads(), 0);
    inputEvent(f, "compositionstart");
    inputEvent(f, "compositionend", { data: "你好" });
    assert.equal(
      f.texts.length,
      2,
      "identical consecutive commits are not deduplicated",
    );
  } finally {
    f.controller.dispose();
  }
  assert.equal(f.rfb.target, null);
});

for (const capability of [false, true]) {
  test(`preedit preview respects guest support (${capability}) and clears after commit or cancel`, async () => {
    const clock = fakeClock();
    let password = false;
    const f = fixture(false, true, { ...clock,
      surface: {getBoundingClientRect: () => ({left:10,top:20,width:800,height:600})},
      caretRect: async () => ({available:true,context:"a".repeat(32),preedit_supported:capability,password,
        rect:[240,120,0,24],width:800,height:600}),
      compositionResult: () => ({available:true,context:"a".repeat(32),preedit_supported:capability,password}),
    });
    try {
      f.rfb.focus(); await clock.advance(0);
      inputEvent(f, "compositionstart"); f.target.value = "nihao";
      inputEvent(f,"input",{inputType:"insertCompositionText",isComposing:true});
      await clock.advance(0);
      assert.equal(f.previews.length, capability ? 0 : 1);
      if (!capability) {
        assert.equal(f.previews[0].textContent,"nihao");
        assert.equal(f.previews[0].style.left,"250px");
        assert.equal(f.previews[0].style.top,"140px");
        assert.equal(f.previews[0].hidden,false);
      }
      inputEvent(f,"compositionend",{data:"你好"});
      if (!capability) assert.equal(f.previews[0].hidden,true);
      inputEvent(f,"compositionstart"); f.target.value = "cancel";
      inputEvent(f,"input",{inputType:"insertCompositionText",isComposing:true});
      inputEvent(f,"compositionend",{data:""});
      if (!capability) assert.equal(f.previews[0].hidden,true);
      password = true; await clock.advance(caretPollFast);
      inputEvent(f,"compositionstart"); f.target.value = "secret";
      inputEvent(f,"input",{inputType:"insertCompositionText",isComposing:true});
      assert(f.previews.every(preview => preview.hidden));
    } finally { f.controller.dispose(); }
    assert(f.previews.every(preview => preview.removed));
  });
}

test("browser composition is forwarded as preedit, then committed separately", async () => {
  const f = fixture(false, true);
  await new Promise((resolve) => setTimeout(resolve, 5));
  try {
    f.rfb.focus();
    inputEvent(f, "compositionstart");
    f.target.value = "nihao";
    inputEvent(f, "compositionupdate", { data: "nihao" });
    inputEvent(f, "input", { data: "nihao", inputType: "insertCompositionText", isComposing: true });
    await Promise.resolve();
    inputEvent(f, "compositionend", { data: "你好" });
    await new Promise((resolve) => setImmediate(resolve));
    assert.deepEqual(f.texts, []);
    assert.equal(f.compositions[0].mode, "begin");
    assert.equal(new Set(f.compositions.map(value => value.session)).size, 1);
    assert.deepEqual(f.compositions.map(value => value.sequence), [0, 1, 2]);
    assert.deepEqual(JSON.parse(JSON.stringify(f.compositions.slice(1).map(({session, sequence, ...value}) => value))), [
      { id: "tab-1", mode: "update", text: "nihao", selectionStart: 5, selectionEnd: 5 },
      { id: "tab-1", mode: "commit", text: "你好", selectionStart: 0, selectionEnd: 0 },
    ]);
  } finally {
    f.controller.dispose();
  }
});

// Timers and the clock advance together, one due timer at a time.
function fakeClock() {
  let now = 1_000_000, sequence = 0;
  const timers = new Map();
  return {
    Date: { now: () => now },
    setTimeout: (run, delay = 0) => { timers.set(++sequence, { at: now + delay, run }); return sequence; },
    clearTimeout: (id) => { timers.delete(id); },
    async advance(duration) {
      const end = now + duration;
      for (;;) {
        const due = [...timers].filter(([, timer]) => timer.at <= end).sort((a, b) => a[1].at - b[1].at || a[0] - b[0])[0];
        if (!due) break;
        timers.delete(due[0]);
        now = due[1].at;
        due[1].run();
        for (let turn = 0; turn < 8; turn++) await Promise.resolve();
      }
      now = end;
    },
  };
}

test("Windows WebView2 composes successive Pinyin phrases in the page without a native editor", async () => {
  const clock = fakeClock();
  const calls = [];
  const f = fixture(true, true, {
    ...clock,
    surface: {
      width: 800, height: 600,
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
    },
    native: async (name, value) => { calls.push({ name, value }); return true; },
  });
  try {
    // The Windows shell does not set cageNativeIMEAvailable.
    f.win.chrome = { webview: {} };
    f.setMode("native");
    f.rfb.focus();
    await clock.advance(0);
    assert.equal(f.key("keydown", "a", "KeyA").defaultPrevented, false);
    assert.equal(f.key("keyup", "a", "KeyA").cancelBubble, false);
    assert.deepEqual(f.texts, []);
    for (const [pinyin, word] of [["wo", "我"], ["jintian", "今天"]]) {
      inputEvent(f, "compositionstart");
      f.target.value = pinyin;
      inputEvent(f, "input", { data: pinyin, inputType: "insertCompositionText", isComposing: true });
      inputEvent(f, "compositionend", { data: word });
      await new Promise(resolve => setImmediate(resolve));
      await clock.advance(caretPollFast);
    }
    assert.equal(calls.some(({ name }) => name === "remoteInput"), false);
    assert.deepEqual(f.compositions.filter(e => e.mode === "commit").map(e => e.text), ["我", "今天"]);
  } finally { f.controller.dispose(); }
});

test("a WebView phrase is sent once, addressed to the tab that accepted it", async () => {
  const clock = fakeClock();
  const inserted = [];
  const f = fixture(false, false, {
    ...clock,
    insertText: async (text, options = {}) => inserted.push({ text, ...options }),
  });
  try {
    f.win.chrome = { webview: {} };
    f.setMode("native");
    f.rfb.focus();
    for (const character of "中国") f.key("keydown", character, "");
    f.setTabId("tab-2");
    // The guest /insert-text handler rejects this id once the tab is no longer
    // active. The host still addresses the original tab instead of the new one.
    assert.deepEqual(inserted, []);
    await clock.advance(8);
    assert.deepEqual(inserted, [{ text: "中国", committed: true, target: "tab-1" }]);
    f.key("keydown", "a", "KeyA");
    await clock.advance(20);
    assert.deepEqual(inserted, [{ text: "中国", committed: true, target: "tab-1" }]);
  } finally { f.controller.dispose(); }
});

test("Windows WebView2 keeps the IME anchor stable while composing", async () => {
  const clock = fakeClock();
  let caret = [240, 120, 0, 24];
  const f = fixture(false, true, {
    ...clock,
    surface: {
      width: 800, height: 600,
      getBoundingClientRect: () => ({ left: 10, top: 20, width: 800, height: 600 }),
    },
    caretRect: async () => ({ available: true, context: "a".repeat(32), rect: caret }),
  });
  const anchor = () => [f.target.style.left, f.target.style.top, f.target.style.height];
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    await clock.advance(0);
    assert.deepEqual(anchor(), ["250px", "140px", "24px"]);
    assert.equal(f.target.style.width, "480px");
    assert.equal(f.target.style.whiteSpace, "pre");

    inputEvent(f, "compositionstart");
    for (const [text, rect] of [["w", [249, 120, 0, 25]], ["wo", [259, 123, 0, 24]]]) {
      caret = rect;
      f.target.value = text;
      inputEvent(f, "compositionupdate", { data: text });
      inputEvent(f, "input", { data: text, inputType: "insertCompositionText", isComposing: true });
      await clock.advance(caretPollFast);
      assert.deepEqual(anchor(), ["250px", "140px", "24px"]);
      assert.equal(f.target.style.width, "480px");
    }

    caret = [264, 120, 0, 24];
    inputEvent(f, "compositionend", { data: "我" });
    await clock.advance(caretPollFast);
    assert.deepEqual(anchor(), ["274px", "140px", "24px"]);
    assert.deepEqual(f.compositions.map(({ mode, text }) => [mode, text]), [
      ["begin", undefined], ["update", "w"], ["update", "wo"], ["commit", "我"],
    ]);
  } finally { f.controller.dispose(); }
});

test("WebView2 browser input combines a per-character phrase and keeps it on its tab (#1552)", async () => {
  const clock = fakeClock();
  const calls = [], inserted = [];
  const f = fixture(true, true, {
    ...clock,
    surface: {
      width: 800, height: 600,
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
    },
    native: async (name, value) => { calls.push(name); return true; },
    insertText: async (text, options = {}) => inserted.push({ text, ...options }),
  });
  const type = text => {
    f.target.value = text;
    inputEvent(f, "input", { data: text, inputType: "insertText" });
  };
  try {
    // The Windows shell no longer sets cageNativeIMEAvailable, so focus
    // stays in the page textarea and its input events are coalesced.
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    await clock.advance(0);
    for (const char of "今天天气很好") type(char);
    await clock.advance(8);
    type("中文");
    f.key("keydown", "Enter", "Enter");
    type("旧标签");
    f.setTabId("tab-2");
    await clock.advance(8);
    // The guest rejects the last insertion for the inactive tab-1 rather
    // than writing it into tab-2.
    assert.deepEqual(inserted, [
      { text: "今天天气很好", committed: true, target: "tab-1" },
      { text: "中文", committed: true, target: "tab-1" },
      { text: "旧标签", committed: true, target: "tab-1" },
    ]);
    assert.equal(calls.includes("remoteInput"), false);
  } finally { f.controller.dispose(); }
});

test("Windows WebView2 sends a phrase delivered per ideograph as one insertion", async () => {
  const clock = fakeClock();
  const f = fixture(false, false, { ...clock });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    for (const character of "今天天") assert.equal(f.key("keydown", character, "").defaultPrevented, true);
    for (const character of "气很好") {
      f.target.value = character;
      inputEvent(f, "input", { data: character, inputType: "insertText" });
    }
    assert.deepEqual(f.texts, []);
    await clock.advance(8);
    assert.deepEqual(f.texts, ["今天天气很好"]);
    await clock.advance(100);
    assert.deepEqual(f.texts, ["今天天气很好"]);
  } finally { f.controller.dispose(); }
});

test("a stream of ideographs flushes eight milliseconds after the first character", async () => {
  const clock = fakeClock();
  const f = fixture(false, false, { ...clock });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    f.key("keydown", "中", "");
    await clock.advance(7);
    f.key("keydown", "国", "");
    await clock.advance(1);
    assert.deepEqual(f.texts, ["中国"]);
  } finally { f.controller.dispose(); }
});

test("a single oversized dictation bypasses the buffer intact after earlier text", async () => {
  const clock = fakeClock();
  const f = fixture(false, false, { ...clock });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    const dictated = "中".repeat(1023) + "🙂";
    f.key("keydown", "前", "");
    f.target.value = dictated;
    inputEvent(f, "input", { data: dictated, inputType: "insertText" });
    assert.deepEqual(f.texts, ["前", dictated]);
    await clock.advance(8);
    assert.deepEqual(f.texts, ["前", dictated]);
  } finally { f.controller.dispose(); }
});

test("switching panes drains text accepted by the old pane and ignores subsequent input", async () => {
  const clock = fakeClock();
  let active = true;
  const delivered = [];
  const f = fixture(false, false, {
    ...clock, isActive: () => active,
    insertText: async (text, { committed }) => {
      if (active || committed) delivered.push(text);
    },
  });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    f.key("keydown", "中", "");
    active = false;
    f.controller.deactivate();
    f.key("keydown", "文", "");
    await clock.advance(8);
    assert.deepEqual(delivered, ["中"]);
  } finally { f.controller.dispose(); }
});

test("closing the original connection keeps undelivered text available for manual recovery", async () => {
  const clock = fakeClock(), recovered = [];
  let active = true;
  const f = fixture(false, false, {
    ...clock, isActive: () => active,
    insertText: async () => { throw new Error("Input disconnected"); },
    onFallback: text => recovered.push(text),
  });
  f.win.chrome = { webview: {} };
  f.rfb.focus();
  f.key("keydown", "字", "");
  active = false;
  f.controller.dispose();
  await clock.advance(8);
  assert.deepEqual(recovered, ["字"]);
});

test("a pending phrase is sent before the next key, click, composition or blur", async () => {
  const clock = fakeClock();
  const f = fixture(false, false, { ...clock });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    const steps = [
      () => f.key("keydown", "Enter", "Enter"),
      () => f.armCopy(),
      () => inputEvent(f, "compositionstart"),
      () => inputEvent(f, "blur"),
    ];
    for (const [index, step] of steps.entries()) {
      f.key("keydown", "中", "");
      f.key("keydown", "国", "");
      step();
      assert.equal(f.texts.length, index + 1);
      assert.equal(f.texts.at(-1), "中国");
      inputEvent(f, "compositionend", { data: "" });
      f.rfb.focus();
    }
    await clock.advance(100);
    assert.deepEqual(f.texts, ["中国", "中国", "中国", "中国"]);
  } finally { f.controller.dispose(); }
});

test("a pending phrase is sent when the input is disposed", async () => {
  const clock = fakeClock();
  const f = fixture(false, false, { ...clock });
  f.win.chrome = { webview: {} };
  f.rfb.focus();
  f.key("keydown", "中", "");
  f.controller.dispose();
  assert.deepEqual(f.texts, ["中"]);
  await clock.advance(100);
  assert.deepEqual(f.texts, ["中"]);
});

test("the first composition after a click is committed through the validated insertion", async () => {
  const clock = fakeClock();
  const f = fixture(false, true, { ...clock });
  try {
    f.win.chrome = { webview: {} };
    f.rfb.focus();
    await clock.advance(0);
    f.armCopy();
    inputEvent(f, "compositionstart");
    f.target.value = "zhongguo";
    inputEvent(f, "input", { data: "zhongguo", inputType: "insertCompositionText", isComposing: true });
    inputEvent(f, "compositionend", { data: "中国" });
    await clock.advance(8);
    assert.deepEqual(f.compositions, []);
    assert.deepEqual(f.texts, ["中国"]);

    await clock.advance(caretPollFast);
    inputEvent(f, "compositionstart");
    inputEvent(f, "compositionend", { data: "今天" });
    await clock.advance(8);
    assert.deepEqual(f.compositions.filter(e => e.mode === "commit").map(e => e.text), ["今天"]);
    assert.deepEqual(f.texts, ["中国"]);

    f.armCopy();
    inputEvent(f, "compositionstart");
    inputEvent(f, "compositionend", { data: "" });
    await clock.advance(8);
    assert.deepEqual(f.texts, ["中国"]);
  } finally { f.controller.dispose(); }
});
test("releasing native input cancels the active composition before its late end event", async () => {
  const clock = fakeClock();
  const calls = [];
  let available = true;
  const f = fixture(true, true, {
    ...clock,
    surface: {
      width: 800,
      height: 600,
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
    },
    caretRect: async () => available
      ? { available, context: "a".repeat(32), rect: [240, 120, 0, 24] }
      : { available },
    native: async (name, value) => {
      if (name === "remoteInput") calls.push(value);
      return true;
    },
  });
  const nativeEvent = (kind, owner) => {
    f.win.dispatchEvent(new CustomEvent("cage-native-input", {
      detail: { kind, owner, text: "late text" },
    }));
  };
  try {
    f.win.cageNativeIMEAvailable = true;
    f.rfb.focus();
    await clock.advance(0);
    const { owner } = calls[0];
    assert.equal(calls[0].operation, "activate");
    nativeEvent("compositionstart", owner);
    await new Promise(resolve => setImmediate(resolve));

    available = false;
    await clock.advance(caretPollFast);
    assert.equal(calls.at(-1).operation, "deactivate");
    nativeEvent("compositionend", owner);
    assert.deepEqual(f.compositions.map(value => value.mode), ["begin", "cancel"]);
    assert.equal(f.compositions[1].session, f.compositions[0].session);
    assert.deepEqual(f.texts, []);

    const backspace = f.key("keydown", "Backspace", "Backspace");
    assert.equal(backspace.cancelBubble, false,
      "Backspace should reach the transport keyboard listener");
    available = true;
    await clock.advance(caretPollFast);
    assert.equal(calls.at(-1).operation, "activate");
    assert.notEqual(calls.at(-1).owner, owner);
  } finally {
    f.controller.dispose();
  }
});

test("caret readings back off while the viewer is quiet and resume with input", async () => {
  const clock = fakeClock();
  let readings = 0;
  const f = fixture(false, true, { ...clock, caretRect: async () => {
    readings++;
    return { available: true, context: "a".repeat(32), rect: [240, 120, 0, 24] };
  } });
  try {
    f.rfb.focus();
    await clock.advance(2900);
    assert.equal(readings, 12);
    readings = 0;
    // The earlier fixed interval read the caret 240 times in this minute.
    await clock.advance(60000);
    assert.ok(readings >= 30 && readings <= 50, `${readings} readings`);
    readings = 0;
    await clock.advance(1900);
    assert.equal(readings, 1);
    // Input reschedules a slow wait instead of waiting it out.
    f.key("keydown", "a", "KeyA");
    readings = 0;
    await clock.advance(250);
    assert.equal(readings, 1);
    await clock.advance(1000);
    assert.equal(readings, 5);
  } finally {
    f.controller.dispose();
  }
});

test("Windows WebView2 requests no native editor when guest focus drops", async () => {
  const clock = fakeClock();
  const calls = [];
  let available = true;
  const f = fixture(true, true, {
    ...clock,
    surface: { width: 640, height: 480, getBoundingClientRect: () => ({ left: 0, top: 0, width: 640, height: 480 }) },
    caretRect: async () => available ? { available, context: "a".repeat(32), rect: [16, 20, 1, 24] } : { available },
    native: async (name, value) => { calls.push({ name, value }); return true; },
  });
  f.win.chrome = { webview: {} };
  f.setMode("native");
  f.rfb.focus();
  try {
    await clock.advance(0);
    assert.equal(f.key("keydown", "z", "KeyZ").defaultPrevented, false);
    available = false;
    f.doc.activeElement = f.local;
    for (const fire of [
      () => f.doc.dispatchEvent(new Event("pointerdown")),
      () => f.key("keydown", "Tab", "Tab"),
      () => f.win.dispatchEvent(new Event("cage-window-deactivated")),
      () => f.win.dispatchEvent(new Event("blur")),
    ]) fire();
    f.setTabId("tab-2");
    await clock.advance(250);
    assert.equal(calls.some(({ name }) => name === "remoteInput"), false);
    assert.equal(f.doc.activeElement, f.local);
  } finally { f.controller.dispose(); }
});

test("a composition begins from the last reading of a quiet viewer", async () => {
  const clock = fakeClock();
  const f = fixture(false, true, clock);
  try {
    f.rfb.focus();
    await clock.advance(60000);
    // Just before the next slow reading, the latest one is two seconds old.
    await clock.advance(1900);
    inputEvent(f, "compositionstart");
    assert.equal(f.compositions[0]?.mode, "begin");
    assert.equal(f.compositions[0].context, "a".repeat(32));
  } finally {
    f.controller.dispose();
  }
});

test("queued composition stays bound to its original browser tab", async () => {
  const f = fixture(false, true);
  await new Promise((resolve) => setTimeout(resolve, 5));
  f.rfb.focus();
  inputEvent(f, "compositionstart");
  f.target.value = "nihao";
  inputEvent(f, "input", { data: "nihao", inputType: "insertCompositionText", isComposing: true });
  f.setTabId("tab-2");
  inputEvent(f, "compositionend", { data: "你好" });
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(f.compositions.map(value => value.mode), ["begin", "update"]);
  assert.ok(f.statuses.includes("Input target changed"));
  f.controller.dispose();
});

test("cancelled and disconnected compositions do not insert text", () => {
  const f = fixture();
  f.rfb.focus();
  inputEvent(f, "compositionstart");
  inputEvent(f, "compositionend", { data: "" });
  assert.deepEqual(f.keys, []);
  inputEvent(f, "compositionstart");
  f.controller.dispose();
  inputEvent(f, "compositionend", { data: "迟到的文本" });
  assert.deepEqual(f.keys, []);
  assert.deepEqual(f.texts, []);
});

test("text input without a composition supports emoji and clears the host buffer", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.target.value = "🙂";
    inputEvent(f, "input", { data: "🙂", inputType: "insertText" });
    assert.deepEqual(f.keys, []);
    assert.deepEqual(f.texts, ["🙂"]);
    assert.equal(f.target.value, "");
  } finally {
    f.controller.dispose();
  }
});

test("fullwidth punctuation without composition uses text, while host punctuation keeps its default action", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    for (const character of ["？", "？", "，", "。", "！", "🙂"]) {
      assert.equal(f.key("keydown", character, "Slash", { shiftKey: true }).defaultPrevented, true);
      f.key("keyup", character, "Slash");
    }
    assert.deepEqual(f.texts, ["？", "？", "，", "。", "！", "🙂"]);
    assert.deepEqual(f.keys, []);
    assert.equal(f.key("keydown", "?", "Slash", { shiftKey: true }).defaultPrevented, false);
    f.target.value = "？";
    inputEvent(f, "input", { data: "？", inputType: "insertText" });
    assert.equal(f.texts.at(-1), "？");
    assert.equal(f.key("keydown", "?", "Slash", { ctrlKey: true }).defaultPrevented, false);
  } finally { f.controller.dispose(); }
});
test("ASCII punctuation is committed on release when the host IME stays silent", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    assert.equal(f.key("keydown", "?", "Slash", { shiftKey: true }).defaultPrevented, false);
    assert.deepEqual(f.texts, []);
    f.key("keyup", "?", "Slash", { shiftKey: true });
    assert.deepEqual(f.texts, ["?"]);
    assert.deepEqual(f.keys, []);
  } finally { f.controller.dispose(); }
});
test("an IME answer keeps the chosen punctuation without repeating it", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.target.value = "？";
    inputEvent(f, "input", { data: "？", inputType: "insertText" });
    f.key("keyup", "?", "Slash", { shiftKey: true });
    assert.deepEqual(f.texts, ["？"]);
    assert.deepEqual(f.keys, []);
  } finally { f.controller.dispose(); }
});
test("ASCII punctuation is committed after a wait when the release is also lost", async () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "!", "Digit1", { shiftKey: true });
    assert.deepEqual(f.texts, []);
    await new Promise(resolve => setTimeout(resolve, 200));
    assert.deepEqual(f.texts, ["!"]);
  } finally { f.controller.dispose(); }
});
test("an IME answer after release replaces nothing once the literal was sent", async () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.key("keyup", "?", "Slash", { shiftKey: true });
    assert.deepEqual(f.texts, ["?"]);
    f.target.value = "？";
    inputEvent(f, "input", { data: "？", inputType: "insertText" });
    assert.deepEqual(f.texts, ["?"], "a late IME answer must not repeat the key");
    assert.equal(f.target.value, "");
    await new Promise(resolve => setTimeout(resolve, 200));
    assert.deepEqual(f.texts, ["?"]);
    // The late answer only consumes its own key; later typing is unaffected.
    f.key("keydown", "!", "Digit1", { shiftKey: true });
    f.target.value = "！";
    inputEvent(f, "input", { data: "！", inputType: "insertText" });
    f.key("keyup", "!", "Digit1", { shiftKey: true });
    assert.deepEqual(f.texts, ["?", "！"]);
  } finally { f.controller.dispose(); }
});
test("a late IME composition does not repeat a punctuation key sent on release", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.key("keyup", "?", "Slash", { shiftKey: true });
    inputEvent(f, "compositionstart");
    inputEvent(f, "compositionend", { data: "？" });
    assert.deepEqual(f.texts, ["?"]);
    inputEvent(f, "compositionstart");
    inputEvent(f, "compositionend", { data: "你好" });
    assert.deepEqual(f.texts, ["?", "你好"]);
  } finally { f.controller.dispose(); }
});
test("a silent IME does not swallow an emoji chosen after a punctuation key", () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.key("keyup", "?", "Slash", { shiftKey: true });
    f.target.value = "🙂";
    inputEvent(f, "input", { data: "🙂", inputType: "insertText" });
    assert.deepEqual(f.texts, ["?", "🙂"]);
  } finally { f.controller.dispose(); }
});
test("a pending punctuation key is dropped when the remote tab changes before release", async () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.setTabId("tab-2");
    f.key("keyup", "?", "Slash", { shiftKey: true });
    assert.deepEqual(f.texts, []);
    f.key("keydown", "!", "Digit1", { shiftKey: true });
    f.setTabId("tab-1");
    await new Promise(resolve => setTimeout(resolve, 200));
    assert.deepEqual(f.texts, [], "the timer must not send to another tab either");
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.setTabId("tab-2");
    f.target.value = "？";
    inputEvent(f, "input", { data: "？", inputType: "insertText" });
    assert.deepEqual(f.texts, [], "an answer for the old tab must not reach the new one");
    f.key("keyup", "?", "Slash", { shiftKey: true });
    f.key("keydown", "?", "Slash", { shiftKey: true });
    f.key("keyup", "?", "Slash", { shiftKey: true });
    assert.deepEqual(f.texts, ["?"], "the new tab accepts keys pressed in it");
  } finally { f.controller.dispose(); }
});
test("a pending punctuation key is dropped when the input loses focus", async () => {
  const f = fixture();
  try {
    f.rfb.focus();
    f.key("keydown", "?", "Slash", { shiftKey: true });
    inputEvent(f, "blur");
    f.key("keyup", "?", "Slash", { shiftKey: true });
    f.rfb.focus();
    f.key("keydown", "!", "Digit1", { shiftKey: true });
    f.win.dispatchEvent(new Event("blur"));
    await new Promise(resolve => setTimeout(resolve, 200));
    assert.deepEqual(f.texts, []);
  } finally { f.controller.dispose(); }
});
test("local fields and native keyboard mode do not acquire mapped shortcuts", () => {
  const f = fixture();
  try {
    f.doc.activeElement = f.local;
    assert.equal(
      f.key("keydown", "f", "KeyF", { metaKey: true }).defaultPrevented,
      false,
    );
    assert.equal(f.keys.length, 0);
    f.rfb.focus();
    f.setMode("native");
    f.key("keydown", "f", "KeyF", { metaKey: true });
    assert.equal(f.keys.length, 0);
  } finally {
    f.controller.dispose();
  }
});
test("background clipboard notifications never write to the host", async () => {
  const f = fixture();
  try {
    const clipboard = new Event("clipboard");
    clipboard.detail = { text: "guest text" };
    f.rfb.dispatchEvent(clipboard);
    await Promise.resolve();
    assert.equal(f.reads(), 0);
    assert.deepEqual(f.writes, []);
    f.key("keydown", "c", "KeyC", { metaKey: true });
    f.rfb.dispatchEvent(clipboard);
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(f.writes, ["guest text"]);
  } finally {
    f.controller.dispose();
  }
});
test("native menu paste accepts every rapid gesture, without debouncing", async () => {
  const f = fixture(true);
  try {
    for (let i = 0; i < 10; i++)
      f.key("keydown", "v", "KeyV", { metaKey: true });
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(f.reads(), 10);
    assert.equal(f.pastes.length, 10);
    assert.ok(f.pastes.every((t) => t === "中文🙂"));
  } finally {
    f.controller.dispose();
  }
});
test("outside Mac mode Alt+Tab sends no Alt to the guest", () => {
  const f = fixture();
  try {
    f.setMode("native");
    assert.equal(f.key("keydown", "Alt", "AltLeft", { altKey: true }).defaultPrevented, true);
    f.win.dispatchEvent(new Event("blur"));
    f.key("keyup", "Alt", "AltLeft");
    assert.deepEqual(f.keys, []);
    f.key("keydown", "Alt", "AltLeft", { altKey: true });
    f.win.dispatchEvent(new Event("cage-window-deactivated"));
    f.key("keyup", "Alt", "AltLeft");
    assert.deepEqual(f.keys, []);
  } finally {
    f.controller.dispose();
  }
});

test("outside Mac mode a lone Alt still reaches the guest as a full press", () => {
  const f = fixture();
  try {
    f.setMode("native");
    f.key("keydown", "Alt", "AltLeft", { altKey: true });
    f.key("keydown", "Alt", "AltLeft", { altKey: true, repeat: true });
    assert.deepEqual(f.keys, []);
    assert.equal(f.key("keyup", "Alt", "AltLeft").cancelBubble, true);
    assert.deepEqual(f.keys, [[0xffe9, "AltLeft", true], [0xffe9, "AltLeft", false]]);
  } finally {
    f.controller.dispose();
  }
});

test("outside Mac mode Alt precedes the next key or click", () => {
  const f = fixture();
  const transport = [];
  f.doc.addEventListener("keydown", (event) => transport.push(["key", event.key]));
  try {
    f.setMode("native");
    f.key("keydown", "Alt", "AltLeft", { altKey: true });
    f.key("keydown", "f", "KeyF", { altKey: true });
    assert.deepEqual(f.keys, [[0xffe9, "AltLeft", true]]);
    assert.deepEqual(transport, [["key", "f"]], "the letter must follow the sent Alt");
    f.key("keyup", "f", "KeyF", { altKey: true });
    f.key("keyup", "Alt", "AltLeft");
    assert.deepEqual(f.keys, [[0xffe9, "AltLeft", true], [0xffe9, "AltLeft", false]]);

    f.keys.length = 0;
    f.key("keydown", "Alt", "AltRight", { altKey: true });
    f.container.dispatchEvent(new Event("pointerdown"));
    assert.deepEqual(f.keys, [[0xffe9, "AltRight", true]]);
    f.win.dispatchEvent(new Event("blur"));
    assert.deepEqual(f.keys.at(-1), [0xffe9, "AltRight", false]);
  } finally {
    f.controller.dispose();
  }
});

test("a native Alt press and release reaches the guest as a full press", async () => {
  const clock = fakeClock();
  const calls = [];
  const f = fixture(true, false, {
    ...clock,
    surface: {
      width: 800,
      height: 600,
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
    },
    caretRect: async () => ({ available: true, context: "a".repeat(32), rect: [240, 120, 0, 24] }),
    native: async (name, value) => {
      if (name === "remoteInput") calls.push(value);
      return true;
    },
  });
  try {
    f.setMode("native");
    f.win.cageNativeIMEAvailable = true;
    f.rfb.focus();
    await clock.advance(0);
    const { owner } = calls[0];
    // The page textarea's events bubble to the document listeners.
    f.target.dispatchEvent = event => f.doc.dispatchEvent(event);
    const nativeKey = kind => f.win.dispatchEvent(new CustomEvent("cage-native-input", {
      detail: { owner, kind, key: "Alt", code: "AltLeft", altKey: kind === "keydown" },
    }));
    nativeKey("keydown");
    assert.deepEqual(f.keys, []);
    nativeKey("keyup");
    assert.deepEqual(f.keys, [[0xffe9, "AltLeft", true], [0xffe9, "AltLeft", false]]);
  } finally {
    f.controller.dispose();
  }
});

test("Mac mode passes Option straight through", () => {
  const f = fixture();
  const transport = [];
  f.doc.addEventListener("keydown", (event) => transport.push(event.key));
  try {
    assert.equal(f.key("keydown", "Alt", "AltLeft", { altKey: true }).defaultPrevented, false);
    assert.deepEqual(transport, ["Alt"]);
    f.win.dispatchEvent(new Event("blur"));
    assert.deepEqual(f.keys, []);
  } finally {
    f.controller.dispose();
  }
});

test("Mac word editing works when Option was pressed before focus, including repeat and selection", () => {
  const f = fixture();
  const leaked = [];
  f.doc.addEventListener("keyup", e => leaked.push(e.code));
  try {
    for (const [key, sym] of [["ArrowLeft", 0xff51], ["ArrowRight", 0xff53], ["Backspace", 0xff08], ["Delete", 0xffff]]) {
      const selection = key.startsWith("Arrow");
      const mods = { altKey: true, shiftKey: selection };
      const chord = [[0xffe3, "ControlLeft", true], ...(selection ? [[0xffe1, "ShiftLeft", true]] : []),
        [sym, key, true], [sym, key, false], ...(selection ? [[0xffe1, "ShiftLeft", false]] : []), [0xffe3, "ControlLeft", false]];
      assert.ok(f.key("keydown", key, key, mods).defaultPrevented);
      f.key("keydown", key, key, { ...mods, repeat: true });
      f.key("keyup", key, key, mods);
      assert.deepEqual(f.keys.splice(0), [...chord, ...chord]);
    }
    assert.deepEqual(leaked, []);
  } finally { f.controller.dispose(); }
});

test("word editing preserves non-Mac keys, IME, Ctrl+Option and Shift+Option deletion", () => {
  const f = fixture();
  try {
    for (const extra of [{ ctrlKey: true }, { isComposing: true }, { keyCode: 229 }, { shiftKey: true }])
      f.key("keydown", "Backspace", "Backspace", { altKey: true, ...extra });
    f.setMode("native");
    f.key("keydown", "ArrowLeft", "ArrowLeft", { altKey: true });
    assert.deepEqual(f.keys, []);
  } finally { f.controller.dispose(); }
});

test("blur or release during word editing cannot reapply Option to the next session", () => {
  for (const finish of ["blur", "keyup", "deactivate"]) {
    const f = fixture();
    try {
      f.key("keydown", "Alt", "AltLeft", { metaKey: true, altKey: true });
      f.key("keydown", "ArrowRight", "ArrowRight", { altKey: true });
      f.key("keyup", "ArrowRight", "ArrowRight", { altKey: true });
      assert.deepEqual(f.keys.splice(0), [
        [0xffe9, "AltLeft", true], [0xffe3, "ControlLeft", true], [0xffe9, "AltLeft", false],
        [0xff53, "ArrowRight", true], [0xff53, "ArrowRight", false], [0xffe3, "ControlLeft", false],
      ]);
      if (finish === "blur") f.win.dispatchEvent(new Event("blur"));
      else if (finish === "keyup") f.key("keyup", "Alt", "AltLeft");
      else f.controller.deactivate();
      f.key("keydown", "v", "KeyV", { altKey: true });
      assert.deepEqual(f.keys, [], finish);
    } finally { f.controller.dispose(); }
  }
});

test("mapped modifier is released even after focus is lost", () => {
  const f = fixture();
  try {
    f.key("keydown", "Shift", "ShiftLeft", { metaKey: true, shiftKey: true });
    f.doc.activeElement = f.local;
    f.win.dispatchEvent(new Event("blur"));
    assert.deepEqual(f.keys, [
      [0xffe1, "ShiftLeft", true],
      [0xffe1, "ShiftLeft", false],
    ]);
  } finally {
    f.controller.dispose();
  }
});

test("a clipboard read finishing after disconnect is not pasted into a stale connection", async () => {
  const f = fixture(true);
  f.controller.readAndPaste();
  f.controller.dispose();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(f.pastes.length, 0);
});

test("verified page copies only write to the host from the focused live tab", async () => {
  const f = fixture();
  const context = f.armCopy();
  const copy = (id = "tab-1", text = "实际复制的文字🙂") => f.controller.receiveCopy({ id, text, context });
  try {
    await copy();
    assert.deepEqual(f.writes, ["实际复制的文字🙂"]);
    await copy("other-tab");
    f.doc.hasFocus = () => false;
    await copy();
    f.doc.hasFocus = () => true;
    f.doc.visibilityState = "hidden";
    await copy();
    f.doc.visibilityState = "visible";
    f.doc.activeElement = f.local;
    await copy();
    f.doc.activeElement = f.target;
    await copy("tab-1", "x".repeat(2 * 1024 * 1024 + 1));
    assert.equal(f.writes.length, 1);
    f.controller.dispose();
    await copy();
    assert.equal(f.writes.length, 1);
  } finally { f.controller.dispose(); }
});

test("copy results from before a focus or tab round-trip cannot write after returning", async () => {
  const f = fixture();
  try {
    const context = f.armCopy();
    const oldCopy = { id: "tab-1", text: "old pending copy", context };
    f.win.dispatchEvent(new Event("blur"));
    const next = f.armCopy();
    assert.notEqual(context, next);
    await f.controller.receiveCopy(oldCopy);
    f.setTabId("tab-2");
    f.controller.cancelCopy();
    f.setTabId("tab-1");
    const latest = f.armCopy();
    await f.controller.receiveCopy({ ...oldCopy, context: next });
    assert.equal(f.writes.length, 0);
    await f.controller.receiveCopy({ ...oldCopy, text: "new copy", context: latest });
    assert.deepEqual(f.writes, ["new copy"]);
  } finally { f.controller.dispose(); }
});

test("native copied PNG uses the host revision captured by its user gesture", async () => {
  const calls = [];
  let revision = 7;
  const f = fixture(true, false, {
    api: async (path, body) => { calls.push([path, body.id]); revision = 8; return { png: "aW1hZ2U=" }; },
    native: async (operation, value) => {
      if (operation === "clipboardRevision") return revision;
      calls.push([operation, value.revision]);
      return { superseded: value.revision !== revision };
    },
  });
  try {
    const context = f.armCopy();
    await f.controller.receiveCopy({ id: "tab-1", context, document: "page-a", clipboard: { id: "opaque-id", mime: "image/png", size: 5 } });
    assert.deepEqual(calls, [["/browser/clipboard", "opaque-id"], ["clipboardSyncWrite", 7]]);
    assert.ok(f.statuses.at(-1).includes("剪贴板已更新"));
  } finally { f.controller.dispose(); }
});

test("a PNG fetched after a focus change cannot write the host clipboard", async () => {
  let finish;
  const f = fixture(true, false, { api: () => new Promise(resolve => { finish = resolve; }) });
  try {
    const context = f.armCopy();
    const pending = f.controller.receiveCopy({ id: "tab-1", context, document: "page-a", clipboard: { id: "opaque-id", mime: "image/png", size: 5 } });
    await new Promise(resolve => setImmediate(resolve));
    f.win.dispatchEvent(new Event("blur"));
    finish({ png: "aW1hZ2U=" });
    await pending;
    assert.deepEqual(f.writes, []);
  } finally { f.controller.dispose(); }
});

test("a private browser cut uses its callback without a duplicate key chord", async () => {
  const actions = [];
  const f = fixture(false, false, {
    copyText: async (_sendCopy, valid, action) => { assert.equal(valid(), true); actions.push(action.key); return { text: "cut result" }; },
  });
  f.setSystemClipboard(false);
  try {
    await f.controller.copy("x");
    assert.deepEqual(actions, ["x"]);
    assert.deepEqual(f.keys, []);
    assert.deepEqual(f.writes, ["cut result"]);
  } finally { f.controller.dispose(); }
});

test("explicit desktop copy preserves the queued native copy keys", async () => {
  const f = fixture(false, false, { copyText: async sendCopy => { await sendCopy(); return { text: "fresh desktop text" }; } });
  try {
    await f.controller.copy();
    assert.deepEqual(f.keys.map(([symbol, , down]) => [symbol, down]), [[0xffe3, true], [99, true], [99, false], [0xffe3, false]]);
    assert.deepEqual(f.writes, ["fresh desktop text"]);
  } finally { f.controller.dispose(); }
});

test("a late browser capability can switch copying from native events to its private adapter", async () => {
  let available = false;
  const f = fixture(false, false, { copyText: () => available ? Promise.resolve({ text: "private copy" }) : undefined });
  try {
    await f.controller.copy();
    assert.equal(f.keys.length, 4);
    const event = new Event("clipboard");
    event.detail = { text: "native event" };
    f.rfb.dispatchEvent(event);
    await new Promise(resolve => setImmediate(resolve));
    assert.deepEqual(f.writes, ["native event"]);
    available = true;
    f.keys.length = 0;
    await f.controller.copy();
    assert.deepEqual(f.keys, []);
    assert.deepEqual(f.writes, ["native event", "private copy"]);
  } finally { f.controller.dispose(); }
});

test("copied text supports two MiB in UTF-8 and rejects larger content", async () => {
  const f = fixture();
  try {
    const context = f.armCopy();
    const text = "界".repeat(Math.floor(2 * 1024 * 1024 / 3));
    await f.controller.receiveCopy({ id: "tab-1", context, text });
    assert.deepEqual(f.writes, [text]);
    await f.controller.receiveCopy({ id: "tab-1", context, text: text + "界" });
    assert.equal(f.writes.length, 1);
  } finally { f.controller.dispose(); }
});

test("clicking between split panes rejects earlier copies after returning", async () => {
  const f = fixture();
  try {
    const leftContext = f.armCopy();
    f.setTabId("tab-2");
    const rightContext = f.armCopy();
    f.setTabId("tab-1");
    const currentContext = f.armCopy();

    // Both panes share one input surface, so these clicks do not cause blur.
    await f.controller.receiveCopy({ id: "tab-1", text: "old left copy", context: leftContext });
    await f.controller.receiveCopy({ id: "tab-2", text: "old right copy", context: rightContext });
    assert.deepEqual(f.writes, []);
    await f.controller.receiveCopy({ id: "tab-1", text: "current left copy", context: currentContext });
    assert.deepEqual(f.writes, ["current left copy"]);
  } finally { f.controller.dispose(); }
});

test("an unrelated RFB clipboard update never authorizes a host write", async () => {
  const f = fixture();
  try {
    const event = new Event("clipboard");
    event.detail = { text: "unrelated guest application" };
    f.rfb.dispatchEvent(event);
    await new Promise(resolve => setImmediate(resolve));
    assert.equal(f.writes.length, 0);
  } finally { f.controller.dispose(); }
});

test("malformed native Command letters retain clipboard and redo semantics", async () => {
  const f = fixture(true);
  try {
    f.key("keydown", "\u0016", "KeyV", { metaKey: true });
    await new Promise((resolve) => setImmediate(resolve));
    assert.equal(f.reads(), 1);
    assert.equal(f.pastes.length, 1);
    assert.equal(f.keys.length, 0);
    for (const letter of ["\ufffd", "\uf700", "Ω"]) {
      f.keys.length = 0;
      f.key("keydown", letter, "KeyZ", { metaKey: true, shiftKey: true });
      assert.deepEqual(
        f.keys.map((k) => [k[0], k[2]]),
        [
          [0xffe3, true],
          [0xffe1, true],
          [90, true],
          [90, false],
          [0xffe1, false],
          [0xffe3, false],
        ],
      );
    }
  } finally {
    f.controller.dispose();
  }
});

test('remote hover shape updates even without an editable focus and rejects arbitrary CSS', async () => {
  const changes = [];
  let cursor = 'text';
  const f = fixture(false, false, {
    surface: { style: { setProperty: (...args) => changes.push(args) } },
    caretRect: async () => ({ available: false, cursor }),
  });
  try {
    await new Promise(resolve => setTimeout(resolve, 20));
    assert.deepEqual(changes.at(-1), ['cursor', 'text', 'important']);
    cursor = 'url(https://invalid.example/cursor)';
    const before = changes.length;
    await new Promise(resolve => setTimeout(resolve, 280));
    assert.equal(changes.length, before);
    cursor = 'default';
    await new Promise(resolve => setTimeout(resolve, 280));
    assert.deepEqual(changes.at(-1), ['cursor', 'default', 'important']);
  } finally { f.controller.dispose(); }
});

{
  test("toolbar hover makes no cursor query and keeps focused IME polling", async () => {
    const clock = fakeClock();
    let readings = 0;
    const f = fixture(false, true, { ...clock, caretRect: async () => {
      readings++;
      return { available: true, context: "a".repeat(32) };
    } });
    try {
      f.doc.activeElement = f.local;
      await clock.advance(1000);
      const before = readings;
      f.container.dispatchEvent(new Event("pointermove"));
      await clock.advance(1000);
      assert.equal(readings, before);
      f.rfb.focus();
      await clock.advance(2500);
      assert.ok(readings > before);
    } finally { f.controller.dispose(); }
  });

  test("copy succeeds while a macOS or Linux native input owns focus and document.hasFocus is false", async () => {
    const clock = fakeClock();
    const nativeWrites = [];
    let hasFocus = true;
    const f = fixture(true, true, {
      ...clock,
      surface: {
        width: 800,
        height: 600,
        getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 600 }),
      },
      caretRect: async () => ({ available: true, context: "b".repeat(32), rect: [240, 120, 0, 24] }),
      native: async (name, value) => {
        if (name === "clipboardRevision") return 7;
        if (name === "clipboardSyncWrite") { nativeWrites.push(value); return { revision: 8 }; }
        return true;
      },
    });
    f.doc.hasFocus = () => hasFocus;
    f.doc.visibilityState = "visible";
    f.win.cageNativeIMEAvailable = true;
    try {
      f.rfb.focus();
      await clock.advance(0);
      // The native IME control now owns focus, so the page reports document.hasFocus() === false.
      hasFocus = false;
      const context = f.armCopy();
      assert.ok(context);
      await f.controller.receiveCopy({ id: "tab-1", text: "windows native copy", context });
      assert.equal(nativeWrites.length, 1);
      assert.equal(nativeWrites[0].text, "windows native copy");
    } finally {
      f.controller.dispose();
    }
  });

  test("first Windows composition after click shows local preedit preview and clears on commit", async () => {
    const clock = fakeClock();
    const f = fixture(false, true, { ...clock });
    try {
      f.win.chrome = { webview: {} };
      f.rfb.focus();
      await clock.advance(0);
      f.armCopy();
      inputEvent(f, "compositionstart");
      f.target.value = "zhongguo";
      inputEvent(f, "input", { data: "zhongguo", inputType: "insertCompositionText", isComposing: true });
      assert.equal(f.previews.length, 1);
      assert.equal(f.previews[0].hidden, false);
      assert.equal(f.previews[0].textContent, "zhongguo");
      inputEvent(f, "compositionend", { data: "中国" });
      assert.equal(f.previews[0].hidden, true);
      await clock.advance(8);
      assert.deepEqual(f.texts, ["中国"]);
    } finally {
      f.controller.dispose();
    }
  });

  test("composition backspace updates guest preedit instead of leaving stale syllables", async () => {
    const clock = fakeClock();
    const f = fixture(false, true, clock);
    try {
      f.rfb.focus();
      await clock.advance(0);
      inputEvent(f, "compositionstart");
      f.target.value = "nihao";
      inputEvent(f, "input", { data: "nihao", inputType: "insertCompositionText", isComposing: true });
      f.target.value = "ni";
      inputEvent(f, "input", { data: null, inputType: "deleteContentBackward", isComposing: true });
      f.target.value = "";
      inputEvent(f, "input", { data: null, inputType: "deleteCompositionText", isComposing: true });
      await clock.advance(0);
      assert.deepEqual(
        f.compositions.filter(e => e.mode === "update").map(e => e.text),
        ["nihao", "ni", ""],
      );
    } finally {
      f.controller.dispose();
    }
  });

  test("Windows AltGr non-ASCII symbols commit text and non-text punctuation passes through", async () => {
    const clock = fakeClock();
    const fallbacks = [];
    const f = fixture(false, true, {
      ...clock,
      caretRect: async () => ({ available: false }),
      onFallback: (text) => fallbacks.push(text),
    });
    try {
      f.rfb.focus();
      await clock.advance(0);
      const euro = f.key("keydown", "€", "KeyE", { ctrlKey: true, altKey: true });
      assert.equal(euro.defaultPrevented, true);
      assert.deepEqual(f.texts, ["€"]);

      const slash = f.key("keydown", "/", "Slash");
      assert.equal(slash.defaultPrevented, false);
      await clock.advance(100);
      assert.deepEqual(f.texts, ["€"]);
      assert.deepEqual(fallbacks, []);
    } finally {
      f.controller.dispose();
    }
  });
}

// Windows AltGr in WebView2: a synthetic ControlLeft, then AltRight reported
// as "Alt" or "AltGraph", then the character with ctrlKey and altKey. The
// noVNC model holds and sends what passes the input layer, so f.keys is the
// key stream on the wire; `held` is what the guest held when text arrived.
const heldKeys = keys => {
  const count = new Map();
  for (const [sym, , down] of keys) count.set(sym, (count.get(sym) || 0) + (down ? 1 : -1));
  return [...count].filter(([, n]) => n > 0).map(([sym]) => sym);
};
function windowsKeyboard({ webview = true, mode = "native" } = {}) {
  const clock = fakeClock();
  const inserted = [];
  let wire = [];
  const f = fixture(false, false, {
    ...clock, novnc: true,
    insertText: async (text) => { inserted.push({ text, held: heldKeys(wire) }); },
  });
  wire = f.keys;
  if (webview) f.win.chrome = { webview: {} };
  f.setMode(mode);
  f.rfb.focus();
  const both = { ctrlKey: true, altKey: true };
  const down = (altKey = "Alt", altCode = "AltRight", after = 0) => {
    f.key("keydown", "Control", "ControlLeft", { ctrlKey: true, timeStamp: 1000 });
    f.key("keydown", altKey, altCode, { ...both, timeStamp: 1000 + after });
  };
  const type = (key, code) => {
    const event = f.key("keydown", key, code, both);
    f.key("keyup", key, code, both);
    return event;
  };
  const up = (altKey = "Alt", altCode = "AltRight") => {
    f.key("keyup", altKey, altCode, { ctrlKey: true });
    f.key("keyup", "Control", "ControlLeft");
  };
  return { ...f, clock, inserted, down, type, up };
}

for (const altKey of ["Alt", "AltGraph"]) {
  test(`Windows AltGr (${altKey}) commits layout symbols once without a held modifier`, async () => {
    const f = windowsKeyboard();
    try {
      // German KeyQ @ and Digit7 {, Spanish Digit2 @ and Digit3 #, and €.
      for (const [key, code] of [["@", "KeyQ"], ["{", "Digit7"], ["@", "Digit2"], ["#", "Digit3"], ["€", "KeyE"]]) {
        f.keys.length = 0;
        f.down(altKey);
        assert.equal(f.type(key, code).defaultPrevented, true, key);
        f.up(altKey);
        assert.deepEqual(f.inserted.splice(0), [{ text: key, held: [] }], key);
        // Alt never reaches the guest; noVNC's Control is released before the text.
        assert.ok(!f.keys.some(([sym, , pressed]) => pressed && [0xffe9, 0xffea, 0x40, 0x7b, 0x23].includes(sym)), key);
        assert.deepEqual(heldKeys(f.keys), [], key + " left a key held");
      }
      await f.clock.advance(1000);
      assert.deepEqual(f.inserted, [], "no late duplicate");
    } finally { f.controller.dispose(); }
  });
}

test("Ctrl+Alt shortcuts that produce no layout text keep their keys", async () => {
  const f = windowsKeyboard();
  try {
    // Fast right Alt (AltGr evidence) with keys that report their own symbol,
    // a slow right Alt and a left Alt: the same keys as before this change.
    for (const [altCode, after, key, code] of [
      ["AltRight", 0, "ArrowLeft", "ArrowLeft"], ["AltRight", 0, "q", "KeyQ"], ["AltRight", 0, "2", "Digit2"],
      ["AltRight", 0, ".", "Period"], ["AltRight", 200, "@", "KeyQ"], ["AltLeft", 0, "@", "KeyQ"],
    ]) {
      const label = `${altCode}+${after}ms+${code}`;
      f.keys.length = 0;
      f.down("Alt", altCode, after);
      assert.equal(f.type(key, code).defaultPrevented, false, label);
      f.up("Alt", altCode);
      const pressed = f.keys.filter(([, , down]) => down).map(([sym]) => sym);
      assert.deepEqual(pressed.slice(0, 2).sort((a, b) => a - b), [0xffe3, 0xffe9], label);
      assert.equal(pressed.length, 3, label);
      assert.deepEqual(heldKeys(f.keys), [], label);
    }
    // IME keys under AltGr stay with the host input method.
    f.down();
    for (const [key, extra] of [["Process", { keyCode: 229 }], ["Dead", {}], ["@", { keyCode: 229 }], ["@", { isComposing: true }]])
      assert.equal(f.key("keydown", key, "Digit2", { ctrlKey: true, altKey: true, ...extra }).defaultPrevented, false, key);
    f.up();
    await f.clock.advance(100);
    assert.deepEqual(f.inserted, []);
  } finally { f.controller.dispose(); }
});

test("a shortcut after AltGr text restores Control and Alt, and blur releases everything", async () => {
  const f = windowsKeyboard();
  try {
    f.down();
    f.type("@", "KeyQ");
    f.keys.length = 0;
    f.type("ArrowLeft", "ArrowLeft");
    const pressed = f.keys.filter(([, , down]) => down).map(([sym]) => sym);
    assert.deepEqual(pressed.slice(0, 2).sort((a, b) => a - b), [0xffe3, 0xffe9]);
    assert.equal(pressed[2], 0xff51);
    f.up();
    assert.deepEqual(heldKeys(f.keys), []);
    for (const finish of ["blur", "cage-window-deactivated"]) {
      f.keys.length = 0;
      f.down();
      f.type("@", "KeyQ");
      f.win.dispatchEvent(new Event(finish));
      f.up();
      assert.deepEqual(heldKeys(f.keys), [], finish);
      assert.ok(!f.keys.some(([sym]) => sym === 0xffe9), finish + " must not send a lone Alt");
    }
    assert.deepEqual(f.inserted.map(({ text }) => text), ["@", "@", "@"]);
  } finally { f.controller.dispose(); }
});

test("Win stays held for a real chord and a lost Win release ends before AltGr text", () => {
  const f = windowsKeyboard();
  try {
    f.key("keydown", "Meta", "MetaLeft", { metaKey: true });
    f.key("keydown", "ArrowLeft", "ArrowLeft", { metaKey: true });
    f.key("keyup", "ArrowLeft", "ArrowLeft", { metaKey: true });
    assert.deepEqual(heldKeys(f.keys), [0xffeb], "Win+ArrowLeft keeps Win");
    // The layout picker consumed the Win release; the next key has no metaKey.
    f.down();
    f.type("@", "KeyQ");
    f.up();
    assert.deepEqual(f.inserted, [{ text: "@", held: [] }]);
    assert.deepEqual(heldKeys(f.keys), []);
  } finally { f.controller.dispose(); }
});

test("AltGr text keeps its order between per-character Chinese and a Pinyin phrase", async () => {
  const f = windowsKeyboard();
  try {
    for (const character of "中国") f.key("keydown", character, "");
    f.down();
    f.type("@", "KeyQ");
    f.up();
    inputEvent(f, "compositionstart");
    f.target.value = "nihao";
    inputEvent(f, "input", { data: "nihao", inputType: "insertCompositionText", isComposing: true });
    inputEvent(f, "compositionend", { data: "你好" });
    await f.clock.advance(8);
    assert.deepEqual(f.inserted.map(({ text }) => text), ["中国", "@", "你好"]);
  } finally { f.controller.dispose(); }
});

for (const [label, options] of [["the system browser workbench", { webview: false }], ["macOS keyboard mode", { mode: "mac" }]]) {
  test(`${label} keeps Ctrl+Alt symbols as keys`, () => {
    const f = windowsKeyboard(options);
    try {
      f.down();
      assert.equal(f.type("@", "KeyQ").defaultPrevented, false);
      f.up();
      assert.deepEqual(f.inserted, []);
      assert.ok(f.keys.some(([sym, , down]) => sym === 0x40 && down));
    } finally { f.controller.dispose(); }
  });
}
