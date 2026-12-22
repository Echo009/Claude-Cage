// Production workbench and RFB input with an isolated recording native bridge.
// The user's OS clipboard, profile and Claude conversations are never accessed.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", { sharedClipboard: true });
let revision = 1, clipboard = { text: "initial host text" };
const writes = [];
const { browser, page, state, errors } = await createWorkbench({
  mockWebSockets: false, url: display.url,
  nativeRequest: request => {
    if (request.action === "clipboardWriteLocalPath") {
      clipboard = { local_only: true, text: request.text };
      revision++;
      return true;
    }
    if (request.action === "clipboardWrite") { clipboard = { text: request.text }; revision++; return true; }
    if (request.action === "clipboardRevision") return revision;
    if (request.action === "clipboardSyncRead") return { ...clipboard, revision };
    if (request.action === "clipboardSyncWrite") {
      if (request.revision !== revision) return { revision, superseded: true };
      clipboard = Object.fromEntries(Object.entries(request).filter(([key]) => ["text","png","files"].includes(key)));
      writes.push(clipboard); return { revision: ++revision };
    }
    return true;
  },
});
const waitFor = async predicate => { for (let attempt = 0; attempt < 100; attempt++) { if (predicate()) return; await page.waitForTimeout(30); } assert.ok(predicate(),"clipboard state did not arrive"); };
try {
  await page.route("**/api/claude-desktop", route => route.fulfill({ json: { installed: true, running: true, failed: false, managed: true, version: "fixture" } }));
  state.status.ready = state.status.vm_running = true;
  await page.reload();
  await page.getByRole("button",{ name:"Claude Desktop", exact:true }).click();
  await page.getByText("正在连接画面",{ exact:true }).waitFor({ state:"hidden" });
  await page.waitForFunction(() => window.cageSharedClipboardActive === true);
  assert.equal(display.stats.clipboardUpdates.at(-1).text,"initial host text");

  for (const content of [{ text:"Claude 消息🙂\n保留换行" },{ png:"fixture-png" },{ files:"10000000-2222-4333-8444-123456789abc" }]) {
    display.sharedClipboard(content);
    await waitFor(() => JSON.stringify(writes.at(-1)) === JSON.stringify(content));
    const count = display.stats.clipboardUpdates.length;
    await page.waitForTimeout(350);
    assert.equal(display.stats.clipboardUpdates.length,count,"native writes must not echo");
  }

  clipboard = { text:"new host copy" }; revision++;
  await page.locator(".remote-canvas canvas").click({ position:{ x:40,y:40 } });
  display.stats.keys.length = 0;
  await page.keyboard.press("Meta+v");
  await waitFor(() => display.stats.keys.some(key => key.down && key.symbol === 118));
  assert.equal(display.stats.clipboardUpdates.at(-1).text,"new host copy");
  const png = await page.evaluate(() => document.createElement("canvas").toDataURL("image/png").split(",")[1]);
  clipboard = { png }; revision++;
  display.stats.keys.length = 0;
  assert.equal(await page.evaluate(() => window.cageEditAction("paste")), true);
  await waitFor(() => display.stats.keys.length >= 4);
  assert.deepEqual(display.stats.keys, [
    { down:true, symbol:0xffe3 }, { down:true, symbol:118 },
    { down:false, symbol:118 }, { down:false, symbol:0xffe3 },
  ]);
  assert.equal(display.stats.clipboardUpdates.at(-1).png, png);
  assert.equal(state.requests.some(request => request.path === "/input/image"),false,"synchronized paste uses the actual guest clipboard");

  await page.getByRole("button",{ name:"工作台", exact:true }).click();
  await page.getByRole("region",{ name:"Claude Desktop", exact:true }).waitFor({ state:"hidden" });
  display.sharedClipboard({ text:"guest background copy" });
  await waitFor(() => clipboard.text === "guest background copy");
  assert.equal(display.stats.clipboardConnections,1,"hiding a canvas retains the shared clipboard");

  await page.getByRole("button", { name: "新建终端", exact: true }).first().click();
  await page.getByRole("menuitem", { name: "普通终端", exact: true }).click();
  await page.waitForFunction(() => document.querySelector(".xterm-rows")?.textContent.includes("Terminal"));
  await page.locator(".xterm-helper-textarea").focus();
  const terminalCopy = "Claude 终端复制 → 共享剪贴板";
  display.terminalOutput(`\x1b]52;c;${Buffer.from(terminalCopy).toString("base64")}\x07`);
  await waitFor(() => clipboard.text === terminalCopy && display.stats.clipboardUpdates.at(-1).text === terminalCopy);

  const connections = display.stats.clipboardConnections;
  display.disconnectClipboard();
  clipboard = { text:"copy during disconnection" }; revision++;
  await waitFor(() => display.stats.clipboardConnections > connections && display.stats.clipboardUpdates.at(-1).text === "copy during disconnection");
  await page.waitForFunction(() => window.cageSharedClipboardActive === true);
  // Exercise the actual file buttons, clipboard poller and reconnect handshake.
  // Deliberately include text alongside local_only so the UI must ignore it.
  const host = "/host-only/Atlas/notes.txt", guest = "/mnt/Atlas/notes.txt";
  const item = (path, kind) => ({ path, id: btoa(path), name: path.split("/").pop(), kind, version: "stamp" });
  await page.route("**/api/file-directory", route => route.fulfill({ json: {
    roots: [item("/", "system")], directory: item("/mnt/Atlas", "directory"),
    entries: [{ ...item(guest, "file"), host_path: host, size: 24 }],
  } }));
  await page.route("**/api/file-directory/host", route => route.fulfill({ json: { path: host } }));
  await page.getByRole("button", { name: "文件目录", exact: true }).click();
  await page.getByRole("button", { name: "复制本机路径 " + host }).click();
  await waitFor(() => clipboard.text === host && display.stats.clipboardUpdates.at(-1).text === "");
  const count = display.stats.clipboardUpdates.length;
  display.disconnectClipboard();
  await waitFor(() => display.stats.clipboardUpdates.length > count);
  assert.equal(display.stats.clipboardUpdates.at(-1).text, "");
  await page.getByRole("button", { name: "复制客机路径 " + guest }).click();
  await waitFor(() => display.stats.clipboardUpdates.at(-1).text === guest);
  assert.ok(!JSON.stringify(display.stats.clipboardUpdates).includes(host));
  assert.deepEqual(errors,[]);
  console.log("PASS: Desktop text/image/files copy, terminal OSC 52 to shared guest clipboard, no echo, native paste, background sharing, reconnect and local-only paths.");
} finally { await browser.close(); await display.close(); }
