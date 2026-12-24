// An account can own the original Desktop and a separate browser profile.
// The API returns the original display first, even when its owner was added last.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const { browser, page, state, errors } = await createWorkbench();
try {
  page.setDefaultTimeout(8000);
  const accounts = [4, 5].map(number => ({
    id: String(number).repeat(24), number, label: "账号" + number,
  }));
  const [a, b] = accounts;
  const instances = [
    { ...b, id: "default", account_id: b.id, running: true },
    { ...a, id: "a".repeat(24), account_id: a.id, browser_profile: true, running: true },
    { ...b, id: "b".repeat(24), account_id: b.id, browser_profile: true, browser_standalone: true },
  ];
  Object.assign(state.status, {
    ready: true, vm_running: true, account_desktops_supported: true, desktop_catalog_revision: 1,
  });
  await page.route("**/api/desktop-instances", route => route.fulfill({
    json: { supported: true, accounts, instances },
  }));
  const stopped = [];
  for (const path of ["claude-desktop/stop", "desktop-instances/*/stop"]) {
    await page.route("**/api/" + path, route => {
      stopped.push(new URL(route.request().url()).pathname);
      return route.fulfill({ json: { id: "job-stop", running: false } });
    });
  }
  await page.reload();
  const browsers = page.locator(".account-desktop-nav.browser-nav");
  const desktops = page.locator(".account-desktop-nav:not(.browser-nav)");
  for (const group of [browsers, desktops]) {
    await group.locator('button.sidebar-link[aria-expanded="false"]').click();
  }
  const numbers = group => group.locator(".account-desktop-list .account-desktop-row button.sidebar-link")
    .evaluateAll(nodes => nodes.map(node => node.title.match(/#\d+/)?.[0]));
  const ids = await numbers(browsers);
  assert.deepEqual(ids, ["#04", "#05"]);
  assert.deepEqual(await numbers(desktops), ids);
  // The original display uses a different endpoint, even in the second row.
  const rows = desktops.locator(".account-desktop-list .account-desktop-row");
  for (const [index, label] of ["关闭实例", "关闭应用"].entries()) {
    const row = rows.nth(index);
    await row.hover();
    await row.locator("button.sidebar-link:enabled").focus();
    await page.keyboard.press("Shift+F10");
    await row.getByRole("button", { name: "关闭", exact: true }).click();
    const dialog = page.getByRole("dialog");
    await Promise.all([
      page.waitForResponse(response => response.url().endsWith("/stop")),
      dialog.getByRole("button", { name: label, exact: true }).click(),
    ]);
    await dialog.waitFor({ state: "hidden" });
  }
  assert.deepEqual(stopped, ["/api/desktop-instances/" + instances[1].id + "/stop", "/api/claude-desktop/stop"]);
  assert.deepEqual(errors, []);
  console.log("PASS browser and Desktop rows follow account order, including the original display");
} finally {
  await browser.close();
}
