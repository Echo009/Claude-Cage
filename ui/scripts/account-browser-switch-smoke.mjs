import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", {
  onTabs(id, send) {
    const item = instances.find(entry => entry.id === id);
    const snapshot = Buffer.from(JSON.stringify({
      tabs: [{ id, kind: "web", title: item.label + " · 示例网页", url: item.url }], active: id,
    }) + "\n");
    send(snapshot.subarray(0, snapshot.indexOf("页") + 1));
    send(snapshot.subarray(snapshot.indexOf("页") + 1));
    return raw => commands.push({ instance: id, ...JSON.parse(raw.toString()) });
  },
});
const instances = ["1234567890abcdef12345678", "1234567890abcdef12345679"].map((id, i) => ({
  id, account_id: String(i + 1).repeat(24), number: i + 1, label: ["个人", "工作"][i], generation: 1,
  url: "https://" + ["personal", "work"][i] + ".example.org/",
  browser_profile: true, browser_standalone: true, browser_only: true, running: true,
}));
const accounts = instances.map(({ account_id: id, label, number }) => ({ id, label, number }));
let registered = true;
const starts = [];
const commands = [];
const { page, browser, errors, state } = await createWorkbench({
  url: display.url, mockWebSockets: false,
  beforeNavigate: async (page, state) => {
    state.status.vm_running = state.status.ready = state.status.account_desktops_supported = true;
    await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
      supported: true, instances: registered ? instances : instances.slice(1), accounts, redirects: {},
    }}));
    await page.route("**/api/claude-account-browsers", route => {
      assert.deepEqual(route.request().postDataJSON(), { account_id: accounts[0].id });
      registered = true;
      return route.fulfill({ json: instances[0] });
    });
    await page.route("**/api/desktop-instances/*/browser", route => {
      starts.push(route.request().url());
      instances[0].running = true;
      instances[0].generation++;
      return route.fulfill({ json: { running: false } });
    });
    await page.route("**/api/desktop-instances/*/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1, browser_tabs: true } }));
  },
});
try {
  page.setDefaultTimeout(6000);
  const nav = page.getByRole("navigation", { name: "主导航" });
  const header = nav.getByRole("button", { name: "浏览器", exact: true });
  assert.equal((await header.innerText()).trim(), "浏览器");
  await header.click();
  async function select(i) {
    const pane = page.locator("#desktop-pane-" + instances[i].id);
    await nav.getByRole("button", { name: "#0" + (i + 1) + " " + instances[i].label, exact: true }).click();
    await pane.locator("canvas").waitFor();
    await pane.locator(".account-desktop-message").waitFor({ state: "hidden" });
    assert.equal(await page.locator(".account-desktop-pane:visible").count(), 1);
    await pane.locator(".browser-headers").waitFor();
    assert.equal(await pane.locator(".address-bar input").inputValue(), instances[i].url);
    return pane.locator("canvas").elementHandle();
  }
  const original = await select(0);
  await page.locator(".account-desktop-screen textarea").focus();
  await page.keyboard.down("ArrowLeft");
  await select(1);
  await page.keyboard.up("ArrowLeft");
  assert.ok(!(await original.isVisible()));
  const shown = page.locator(".account-desktop-pane:visible");
  const menu = shown.getByRole("button", { name: "浏览器菜单" });
  const before = await shown.locator("canvas").boundingBox();
  await menu.press("ArrowDown");
  await shown.getByRole("menuitem", { name: "管理 Cookie" }).waitFor();
  assert.deepEqual(await shown.locator("canvas").boundingBox(), before);
  await page.keyboard.press("Escape");
  assert.ok(await menu.evaluate(node => document.activeElement === node));
  if (process.env.CAGE_TEST_CAPTURE) await page.screenshot({ path: process.env.CAGE_TEST_CAPTURE,
    clip: { x: 0, y: 0, width: 1280, height: 216 } });
  await shown.getByRole("button", { name: "新建网页" }).click();
  await page.evaluate(() => window.cageWorkbenchAction("closeTab"));
  await page.keyboard.press("Control+l");
  await shown.locator(".address-bar input:focus").waitFor();
  await page.keyboard.type("https://account.invalid/");
  await page.keyboard.press("Enter");
  assert.deepEqual(commands.map(c => [c.instance, c.id, c.action]), ["new", "close", "navigate"].map(a => [instances[1].id, instances[1].id, a]));
  assert.equal(commands[0].url, state.settings.browser_home_url);
  assert.equal(commands[2].url, "https://account.invalid/");
  assert.deepEqual(display.stats.keys.filter(k => k.symbol === 0xff51).map(k => k.down), [true, false],
    "the previous account must release held keys on switch");
  await page.evaluate(id => document.addEventListener("click", () => {
    const start = performance.now();
    requestAnimationFrame(function measure() {
      const canvas = document.querySelector("#desktop-pane-" + id + " canvas");
      if (canvas?.offsetWidth) window.switchTime = performance.now() - start;
      else requestAnimationFrame(measure);
    });
  }, { capture: true, once: true }), instances[0].id);
  await select(0);
  await page.waitForFunction(() => window.switchTime !== undefined);
  console.log({ firstAnimationFrameMs: await page.evaluate(() => window.switchTime) });
  console.log({ starts: starts.length, connections: display.stats.connections });
  assert.equal(starts.length, 0, "selecting a running browser launched another job");
  assert.equal(display.stats.connections, 2, "switching back reconnected the display");
  assert.ok(await original.isVisible(), "the original canvas was discarded");
  await page.waitForFunction(() => document.activeElement.closest(".account-desktop-pane[data-focused=true] .account-desktop-screen") !== null);
  await page.locator("#desktop-pane-" + instances[1].id + " canvas").waitFor({ state: "detached", timeout: 9000 });
  assert.ok(await original.isVisible());
  await select(1);
  assert.ok(await original.evaluate(canvas => canvas.isConnected));
  // A guest lifecycle event invalidates the hidden display. Selecting a
  // stopped instance must still invoke the normal startup job.
  instances[0].running = false;
  registered = false;
  state.status.desktop_catalog_revision = 1;
  await page.locator("#desktop-pane-" + instances[0].id + " canvas").waitFor({ state: "detached", timeout: 4000 });
  assert.ok(!(await original.evaluate(canvas => canvas.isConnected)));
  await select(0);
  assert.equal(registered, true, "selecting a legacy account must resolve its own display");
  assert.equal(starts.length, 1);
  assert.ok(starts[0].endsWith("/" + instances[0].id + "/browser"));
  assert.equal(display.stats.connections, 4);
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
  await display.close();
}
