import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const plugin = {
  name: "camoucat", kind: "host", display_name: "Camoucat 指纹浏览器",
  enabled: true, supported: true, contributes: { host_browser: "camoucat" },
};
const messages = [];
let sessions = 0;
let copied = "";
const { page, browser, errors } = await createWorkbench({
  async nativeRequest(request) {
    if (request.action === "clipboardRevision") return 12;
    if (request.action === "clipboardSyncWrite" && request.revision === 12) copied = request.text;
    return null;
  },
  async beforeNavigate(page, state) {
    page.setDefaultTimeout(6000);
    Object.assign(state.status, { local_vm_storage: true, vm_running: true, ready: true,
      safety: { exit_ip: "192.0.2.11", gate: { mode: "open", until: new Date(Date.now() + 120000).toISOString() } } });
    await page.route("**/api/host-tools**", route => route.fulfill({
      json: { plugins: [plugin], folders: [], available: true, enabled: false, drafts: [], entries: [] },
    }));
    await page.routeWebSocket("**/api/host-browser**", socket => {
      sessions++;
      let active = 1;
      const tabs = [{ id: active, url: "" }];
      function publish() {
        socket.send(JSON.stringify({ type: "state", active, language: "de-DE", timezone: "Europe/Berlin", downloads: null, tabs }));
      }
      socket.onMessage(raw => {
        const input = JSON.parse(raw);
        messages.push(input);
        if (input.type === "copy") socket.send(JSON.stringify({ type: "selection", id: input.id, text: "manual copy" }));
        if (input.type === "new") tabs.push({ id: ++active, url: "" });
        if (input.type === "close") { tabs.pop(); active = 1; }
        if (input.type === "navigate") Object.assign(tabs[0], { title: "Example", url: input.url });
        publish();
      });
      publish();
    });
  },
});
try {
  const open = page.getByRole("button", { name: "打开 Camoucat 指纹浏览器", exact: true });
  await open.click();
  const panel = page.getByRole("main", { name: plugin.display_name });
  await panel.getByText("Europe/Berlin").waitFor();
  assert.match(await panel.innerText(), /192\.0\.2\.11/);
  const input = panel.getByRole("textbox", { name: "地址栏" });
  await input.fill("file:///etc/passwd");
  await input.press("Enter");
  await panel.getByText("地址仅支持 http 或 https").waitFor();
  assert.ok(!messages.some(m => m.type === "navigate"));
  await input.fill("demo.invalid");
  await input.press("Enter");
  await panel.getByRole("tab", { name: "Example", selected: true }).waitFor();
  assert.equal(messages.find(m => m.type === "navigate").url, "https://demo.invalid/");
  await panel.locator("canvas").dblclick({ position: { x: 30, y: 30 } });
  await panel.getByRole("button", { name: "新标签页", exact: true }).click();
  await panel.getByText("Europe/Berlin").waitFor();
  assert.ok(messages.some(m => m.type === "mousedown" && m.clickCount === 2), "double-click was lost");
  const modifier = await page.evaluate(() => /Mac/i.test(navigator.platform) ? "Meta" : "Control");
  await panel.getByRole("textbox", { name: "地址栏" }).press(modifier + "+w");
  await panel.getByRole("tab", { name: "Example", selected: true }).waitFor();
  await page.evaluate(() => window.cageNativeAction("newTab"));
  await panel.getByRole("tab", { name: "新标签页", selected: true }).waitFor();
  await page.evaluate(() => window.cageNativeAction("closeTab"));
  await panel.getByRole("tab", { name: "Example", selected: true }).waitFor();
  await panel.locator("canvas").click();
  await panel.locator("textarea.hb-keyboard").evaluate(el => {
    const event = new Event("paste", { bubbles: true, cancelable: true });
    Object.defineProperty(event, "clipboardData", { value: { getData: () => "文".repeat(1100000) } });
    el.dispatchEvent(event);
  });
  await panel.getByText("内容过长，请分段输入。").waitFor({ timeout: 3000 });
  assert.ok(!messages.some(m => m.type === "text"), "oversized paste would disconnect this browser");
  assert.equal(await page.evaluate(() => window.cageEditAction("copy")), true);
  await input.fill("unfinished search");
  await page.getByRole("button", { name: "插件", exact: true }).click();
  // Opening the plugin sidebar alone keeps the current workspace visible.
  assert.ok(await panel.isVisible());
  await page.getByRole("button", { name: /插件市场/ }).first().click();
  await panel.waitFor({ state: "hidden" });
  await page.getByRole("button", { name: "返回工作台侧栏" }).click();
  await open.click();
  await panel.getByRole("tab", { name: "Example", selected: true }).waitFor();
  assert.equal(await input.inputValue(), "unfinished search");
  assert.equal(copied, "manual copy");
  assert.equal(sessions, 1);
  assert.ok(messages.some(m => m.type === "view" && !m.visible));
  await panel.getByRole("button", { name: "关闭浏览器", exact: true }).click();
  await panel.waitFor({ state: "hidden" });
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
