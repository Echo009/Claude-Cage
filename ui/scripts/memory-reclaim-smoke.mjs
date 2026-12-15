// Run after npm run build. Serve only the local build and fixture APIs in Playwright.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { chooseInline, createWorkbench } from "./workbench-fixture.mjs";

const build = new URL("../../internal/workbench/web/", import.meta.url);
const { files } = JSON.parse(await readFile(new URL("build-integrity.json", build), "utf8"));
const origin = "https://workbench.invalid";
const resources = {
  automatic: true, memory_gib: 12, cpus: 5, disk_gib: 24, max_memory_gib: 12, max_cpus: 5,
  recommended_memory_bytes: 12 * 2 ** 30, recommended_cpus: 5,
  configured_memory_bytes: 12 * 2 ** 30, configured_cpus: 5,
  running: true, memory_reclaim_mode: "standard",
};
let sample = { mode: "standard", active: false };
let stale = false;
let reject = false;
let immediateResult;
let holdRead;
let releaseID = 0;
const actions = [];
const allocationWrites = [];
const { browser, page, errors } = await createWorkbench({
  url: origin,
  beforeNavigate: async (page, state) => {
    state.status.ready = state.status.vm_running = true;
    await page.route("**/*", route => {
      const url = new URL(route.request().url());
      if (url.origin !== origin) return route.abort();
      if (url.pathname.startsWith("/api/")) return route.fallback();
      const asset = url.pathname.slice(1) || "index.html";
      if (!Object.hasOwn(files, asset)) return route.abort();
      return route.fulfill({ path: fileURLToPath(new URL(asset, build)) });
    });
    await page.route("**/api/environment/resources", async route => {
      if (route.request().method() !== "GET") {
        allocationWrites.push(route.request().postDataJSON());
        return route.fulfill({ json: { ok: true } });
      }
      const json = { ...resources, observation: resources.running ? {
        observed_at: new Date(Date.now() - (stale ? 30000 : 0)).toISOString(),
        guest: { total_bytes: 12 * 2 ** 30, available_bytes: 8 * 2 ** 30 },
        memory_reclaim: sample,
      } : null };
      if (holdRead) {
        const pause = holdRead;
        holdRead = null;
        await pause;
      }
      return route.fulfill({ json });
    });
    await page.route("**/api/environment/resources/reclaim", route => {
      assert.equal(route.request().method(), "POST");
      const body = route.request().postDataJSON();
      actions.push(body);
      if (reject) return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "测试保存失败" });
      if (body.mode) {
        resources.memory_reclaim_mode = body.mode;
        return route.fulfill({ json: { ok: true, mode: body.mode } });
      }
      const request = String(++releaseID).padStart(16, "0");
      if (immediateResult) sample = { mode: "manual", active: false, trigger: "manual", request, result: immediateResult };
      return route.fulfill({ json: { ok: true, request } });
    });
  },
});

const panel = page.getByRole("region", { name: "计算资源" });
const mode = panel.getByRole("combobox", { name: "内存回收" });
const release = panel.getByRole("button", { name: "一键释放内存" });
const memory = panel.getByLabel("内存上限（GiB）");
const feedback = text => panel.getByText(text, { exact: true }).waitFor();
async function open(container = false) {
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "环境与恢复", exact: true }).click();
  await (container ? panel.getByText("服务器容器资源上限") : memory).waitFor();
}
try {
  await open();
  assert.equal(await mode.innerText(), "标准（默认）");
  assert.equal(await release.count(), 0);
  let resume;
  holdRead = new Promise(resolve => { resume = resolve; });
  const earlier = await page.waitForRequest("**/api/environment/resources");
  await chooseInline(mode, "smart");
  await mode.getByText("智能", { exact: true }).waitFor();
  resume();
  await (await earlier.response()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await mode.innerText(), "智能", "an earlier poll cannot undo a saved mode");
  sample = { mode: "smart", active: true, trigger: "host_warning" };
  await page.reload();
  await open();
  assert.equal(await mode.innerText(), "智能");
  await feedback("正在回收内存…");

  await memory.fill("6");
  reject = true;
  await chooseInline(mode, "manual");
  await panel.getByRole("alert").filter({ hasText: "测试保存失败" }).waitFor();
  assert.equal(await mode.innerText(), "智能");
  assert.equal(await memory.inputValue(), "6");
  reject = false;
  await chooseInline(mode, "manual");
  await release.waitFor();
  assert.equal(await release.isDisabled(), true, "wait for the agent to apply manual mode");
  sample = { mode: "manual", active: false, trigger: "manual", request: "old", result: "complete" };
  stale = true;
  await panel.locator(".setting-summary-row").filter({ hasText: "环境内存用量" }).getByText("等待采样").waitFor();
  assert.equal(await release.isDisabled(), true, "a stale observation cannot authorize release");
  stale = false;
  await feedback("本次回收已完成。");

  await release.dblclick();
  await feedback("已请求回收，等待采样。");
  assert.equal(await release.isDisabled(), true);
  assert.equal(await panel.getByText("本次回收已完成。").count(), 0, "ignore the previous request's result");
  assert.equal(releaseID, 1);
  sample = { mode: "manual", active: true, trigger: "manual", request: "0000000000000001", steps: 1, requested_bytes: 2 ** 30 };
  await feedback("正在回收内存…");
  assert.equal(await release.isDisabled(), true);
  sample = { ...sample, active: false, result: "complete", acknowledged_bytes: 2 ** 30 };
  await feedback("本次回收已完成。");
  immediateResult = "nothing_to_release";
  await release.click();
  await feedback("暂无可回收的内存。");
  immediateResult = "step_timeout";
  await release.click();
  await feedback("回收未完成，请稍后重试。");
  assert.equal(await memory.inputValue(), "6");
  assert.equal(await panel.getByRole("button", { name: "保存资源配置" }).isEnabled(), true);
  assert.deepEqual(actions, [{ mode: "smart" }, { mode: "manual" }, { mode: "manual" }, { release: true }, { release: true }, { release: true }]);
  assert.deepEqual(allocationWrites, []);
  await panel.getByRole("button", { name: "恢复默认" }).click();
  resources.running = false;
  await feedback("环境未运行");
  assert.equal(await release.isDisabled(), true);
  delete resources.memory_reclaim_mode;
  await page.reload();
  await open();
  assert.equal(await mode.count(), 0);
  Object.assign(resources, { runtime: "container", memory_reclaim_mode: "manual" });
  await page.reload();
  await open(true);
  assert.equal(await mode.count(), 0);
  assert.deepEqual(errors, []);
  console.log("Memory reclaim: modes, stale polls, draft isolation, one-shot feedback, failures and unsupported runtimes passed.");
} finally { await browser.close(); }
