import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", { frameInterval: 200 });
const { browser, page, state, errors } = await createWorkbench({
  url: display.url, mockWebSockets: false, viewport: { width: 1000, height: 740 },
});
page.setDefaultTimeout(10000);
let failResize = false, failures = 0;
await page.route("**/api/browser/resize", route => {
  if (failResize) {
    failures++;
    return route.fulfill({ status: 503, body: "display busy" });
  }
  return route.fulfill({ json: { ok: true } });
});
try {
  state.status.ready = state.status.vm_running = true;
  state.tabs = [{ id: "page", kind: "web", title: "Resize", url: "https://example.test" }];
  state.active = "page";
  // The sidebar opens an account browser. A login event still opens the web lane.
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      constructor(url) { super(); if (url.includes("/browser/events")) window.browserEvents = this; }
      close() {}
    };
  });
  state.tabs[0].login = true;
  await page.reload();
  await page.waitForFunction(() => window.browserEvents?.onmessage);
  await page.evaluate(snapshot => window.browserEvents.onmessage({ data: JSON.stringify(snapshot) }),
    { tabs: state.tabs, active: state.active, focus: true });
  const canvas = page.locator(".browser-lane .remote-canvas canvas");
  const pixel = () => canvas.evaluate(c => [...c.getContext("2d").getImageData(c.width - 1, c.height - 1, 1, 1).data]);
  await page.waitForFunction(() => {
    const c = document.querySelector(".browser-lane canvas");
    return c?.width && c.getContext("2d").getImageData(0, 0, 1, 1).data[0] > 0;
  });
  display.pauseFrames(true);
  const oldPixel = await pixel();
  const connections = display.stats.connections;
  const oldBox = await canvas.boundingBox();
  const resized = page.waitForRequest(req => req.url().endsWith("/api/browser/resize") && req.postDataJSON().width > oldBox.width * 2);
  await page.setViewportSize({ width: 1240, height: 760 });
  const box = await page.locator(".browser-lane .remote-canvas").boundingBox();
  const shown = await canvas.boundingBox();
  assert.ok(Math.abs(shown.width - box.width) < 1 && Math.abs(shown.height - box.height) < 1,
    "the previous frame must fill the browser pane before the guest responds");
  const x = Math.floor(box.width * .75), y = Math.floor(box.height * .25);
  await canvas.click({ position: { x, y } });
  assert.ok(Math.abs(display.stats.pointer.x - x / box.width * 640) <= 1);
  assert.ok(Math.abs(display.stats.pointer.y - y / box.height * 480) <= 1);
  const desired = (await resized).postDataJSON();
  assert.equal(desired.width, Math.floor(box.width * 2));
  display.resize(desired); // Send dimensions now, withhold all pixel updates.
  await page.waitForFunction(w => document.querySelector(".browser-lane canvas")?.width === w, desired.width);
  assert.deepEqual(await pixel(), oldPixel, "enlarging must preserve the visible corner until new pixels arrive");
  display.pauseFrames(false);
  await page.waitForFunction(value => {
    const c = document.querySelector(".browser-lane canvas");
    const p = c.getContext("2d").getImageData(c.width - 1, c.height - 1, 1, 1).data;
    return p[3] === 255 && p[0] !== value;
  }, oldPixel[0]);
  failResize = true;
  await page.setViewportSize({ width: 1150, height: 750 });
  const warning = page.getByRole("alert").filter({ hasText: "画面尺寸未能同步" });
  await warning.waitFor();
  const retry = warning.getByRole("button", { name: "重试调整" });
  await retry.waitFor();
  const close = warning.getByRole("button", { name: "关闭", exact: true });
  assert.equal(await close.count(), 1, "a failed resize must not permanently cover the page");
  const covered = await close.boundingBox();
  const before = failures;
  const next = page.waitForResponse(r => r.url().endsWith("/api/browser/resize") && r.status() === 503);
  await close.click();
  await next;
  assert.ok(failures > before, "dismissing must keep automatic retries");
  await warning.waitFor({ state: "hidden" });
  assert.ok(await canvas.evaluate((el, b) => document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2) === el, covered));
  failResize = false;
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith("/api/browser/resize") && r.ok()),
    page.setViewportSize({ width: 1100, height: 750 }),
  ]);
  failResize = true;
  await page.setViewportSize({ width: 1080, height: 750 });
  await warning.waitFor();
  failResize = false;
  await retry.click();
  await warning.waitFor({ state: "hidden" });
  assert.equal(display.stats.connections, connections);
  assert.deepEqual(errors, []);
  console.log("PASS: browser resize fills the pane, preserves the last frame and pointer mapping, then repaints over the same RFB connection");
} catch (error) {
  console.error(error, { errors, stats: display.stats, body: await page.locator("body").innerText() });
  throw error;
} finally {
  await browser.close();
  await display.close();
}
