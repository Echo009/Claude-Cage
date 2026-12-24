import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const probes = [];
let timezone = {};
const { page, browser, state, errors } = await createWorkbench({
  beforeNavigate: async (page, state) => {
    state.settings.location_ipinfo_fallback = true;
    state.settings.timezone = "America/Los_Angeles";
    await page.route("**/api/settings/probe", (route) => {
      probes.push(route.request().postDataJSON());
      return route.fulfill({ json: { ip: "8.8.8.8", country: "United States", country_code: "US", source: "api.ip2location.io", timezone: "", ...timezone } });
    });
  },
});

try {
  const open = async () => {
    await page.getByRole("button", { name: "设置", exact: true }).click();
    await page.getByRole("button", { name: "网络与代理", exact: true }).click();
    await page.locator("summary").filter({ hasText: "加密 DNS" }).click();
  };
  const ipinfo = page.getByRole("switch", { name: /ipinfo\.io/i });
  const ip2 = page.getByRole("switch", { name: /IP2Location\.io/i });
  const save = page.getByRole("button", { name: "保存设置", exact: true });
  await open();
  assert.equal(await ipinfo.isChecked(), true);
  await ip2.waitFor({ timeout: 3000 });
  assert.equal(await ip2.isChecked(), false);
  await ip2.check();
  await ip2.uncheck();
  assert.equal(await save.isVisible(), false, "turning a default-off option back off left unsaved changes");
  await ipinfo.uncheck();
  await ip2.check();
  await page.getByRole("button", { name: "检测当前出口" }).click();
  await page.getByText("United States", { exact: true }).first().waitFor({ timeout: 4000 });
  assert.match(await page.locator(".settings-exit-meta").filter({ hasText: "8.8.8.8" }).innerText(), /api\.ip2location\.io/);
  assert.equal(probes.at(-1).location_ip2location_fallback, true);
  assert.equal(probes.at(-1).location_ipinfo_fallback, false);
  await save.click();
  await save.waitFor({ state: "hidden", timeout: 5000 });
  assert.equal(state.saves.at(-1).timezone, "America/Los_Angeles");
  await open();
  assert.equal(await ipinfo.isChecked(), false);
  assert.equal(await ip2.isChecked(), true);
  timezone = { source: "IP.SB", timezone: "America/New_York", retained_timezone: "America/Los_Angeles" };
  await page.getByRole("button", { name: "检测当前出口" }).click();
  const warning = page.getByText(/时区检测结果不一致.*America\/New_York.*America\/Los_Angeles/);
  await warning.waitFor({ timeout: 4000 });
  assert.equal(await save.isVisible(), false, "a disagreement alone must not change the saved timezone");
  await page.getByRole("button", { name: "时区与语言", exact: true }).click();
  await warning.waitFor();
  const follow = page.getByRole("switch", { name: /跟随出口 IP 的时区/ });
  await follow.uncheck();
  assert.equal(await warning.isVisible(), false);
  assert.equal(await page.getByLabel("系统时区", { exact: true }).inputValue(), "America/Los_Angeles");
  await follow.check();
  await page.getByRole("button", { name: "网络与代理", exact: true }).click();
  await page.locator("summary").filter({ hasText: "加密 DNS" }).click();
  await ip2.uncheck();
  await save.click();
  await save.waitFor({ state: "hidden", timeout: 5000 });
  assert.equal(state.saves.at(-1).location_ip2location_fallback, false);
  assert.equal(state.saves.at(-1).timezone, "America/Los_Angeles");
  assert.equal(probes.length, 2, "no extra lookups on conflict");
  state.status.location = { ...timezone, country_code: "US", ip: "8.8.8.8" };
  await page.reload();
  const clock = page.getByRole("button", { name: /America\/Los_Angeles.*时区分歧/ });
  await clock.click({ timeout: 5000 });
  await warning.waitFor({ timeout: 5000 });
  assert.equal(probes.length, 2);
  assert.deepEqual(errors, []);
  console.log("Independent location opt-ins, probe, time zone retention, save, reload and opt-out passed");
} finally {
  await browser.close();
}
