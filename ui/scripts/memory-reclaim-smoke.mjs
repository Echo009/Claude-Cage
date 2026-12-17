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
  running: true, memory_reclaim_mode: "standard", restart_required: true, memory_reclaim_sample_current: true,
};
let sample = { mode: "standard", active: false };
let serverOffset = 0;
let failRead = false;
let reject = false;
let pendingElsewhere = false;
let refuseSample = false;
let operationBusy = false;
let loseReply = false;
let gatewayError = false;
// Another window switched the mode away just before the click.
let modeElsewhere = false;
// A directory or link holds the reservation's name.
let invalidReservation = false;
const invalidMessage = "内存回收请求记录异常，暂时无法释放内存。异常解除后会自动恢复；若持续出现，请在设置中导出诊断包。";
// Delays an accepted release's reply.
let holdReply;
// memory_reclaim_blocker as the handler reports it: the refusal that set it
// still applies to reads until the test releases the lock or reservation.
let blocker = "";
let publishedElsewhere;
let immediateResult;
let holdRead;
let resumeRead;
const acceptedIDs = [];
const actions = [];
const allocationWrites = [];
const { browser, page, errors } = await createWorkbench({
  url: origin,
  beforeNavigate: async (page, state) => {
    state.status.ready = state.status.vm_running = true;
    await page.clock.install();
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
      if (failRead) return route.fulfill({ status: 503, contentType: "text/plain", body: "读取资源失败" });
      const json = { ...resources, memory_reclaim_blocker: blocker, observation: resources.running ? {
        observed_at: new Date(Date.now() + serverOffset).toISOString(),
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
    await page.route("**/api/environment/resources/reclaim", async route => {
      assert.equal(route.request().method(), "POST");
      const body = route.request().postDataJSON();
      actions.push(body);
      if (reject) return route.fulfill({ status: 500, contentType: "text/plain; charset=utf-8", body: "保存内存回收模式失败。\n" });
      if (body.mode) {
        resources.memory_reclaim_mode = body.mode;
        return route.fulfill({ json: { ok: true, mode: body.mode } });
      }
      assert.match(body.request_id, /^[0-9a-f]{16}$/);
      if (modeElsewhere) {
        holdRead = new Promise(resolve => { resumeRead = resolve; });
        return route.fulfill({ status: 409, headers: { "X-Cage-Recovery": "memory-reclaim-mode" }, contentType: "text/plain; charset=utf-8", body: "请在环境运行时选择手动回收。\n" });
      }
      if (invalidReservation) {
        blocker = "memory-reclaim-invalid";
        return route.fulfill({ status: 409, headers: { "X-Cage-Recovery": "memory-reclaim-invalid" }, contentType: "text/plain; charset=utf-8", body: invalidMessage + "\n" });
      }
      if (operationBusy) {
        blocker = "memory-reclaim-busy";
        holdRead = new Promise(resolve => { resumeRead = resolve; });
        return route.fulfill({ status: 409, headers: { "X-Cage-Recovery": "memory-reclaim-busy" }, contentType: "text/plain; charset=utf-8", body: "另一个操作仍在进行，请稍候\n" });
      }
      // Another window's request still holds the reservation.
      if (pendingElsewhere) {
        blocker = "memory-reclaim-pending";
        return route.fulfill({ status: 409, headers: { "X-Cage-Recovery": "memory-reclaim-pending" }, contentType: "text/plain; charset=utf-8", body: "已有内存回收请求等待处理。\n" });
      }
      // The sample expired just as the request arrived.
      if (refuseSample) {
        // Hold the next read so the test sees the refusal before any new sample.
        holdRead = new Promise(resolve => { resumeRead = resolve; });
        return route.fulfill({ status: 409, headers: { "X-Cage-Recovery": "memory-reclaim-sample" }, contentType: "text/plain; charset=utf-8", body: "请等待当前回收结束或新的内存采样。\n" });
      }
      // Another window's request was published after this page's last read.
      if (publishedElsewhere) {
        sample = publishedElsewhere;
        publishedElsewhere = null;
        holdRead = new Promise(resolve => { resumeRead = resolve; });
      }
      const previous = sample?.request ?? "";
      const request = body.request_id;
      assert.ok(!acceptedIDs.includes(request), "each click has its own ID");
      acceptedIDs.push(request);
      if (loseReply) return route.abort("failed");
      // A gateway in front of the handler failed after it accepted the request.
      if (gatewayError) return route.fulfill({ status: 502, contentType: "text/plain; charset=utf-8", body: "Bad Gateway\n" });
      if (immediateResult) sample = { mode: "manual", active: false, trigger: "manual", request, result: immediateResult };
      if (holdReply) {
        const pause = holdReply;
        holdReply = null;
        await pause;
      }
      return route.fulfill({ json: { ok: true, request, previous } });
    });
  },
});

const panel = page.getByRole("region", { name: "计算资源" });
const mode = panel.getByRole("combobox", { name: "内存回收" });
const release = panel.getByRole("button", { name: "一键释放内存" });
const restart = panel.getByRole("button", { name: "重启并应用已保存配置" });
const usage = panel.locator(".setting-summary-row").filter({ hasText: "环境内存用量" });
const memory = panel.getByLabel("内存上限（GiB）");
const feedback = text => panel.getByText(text, { exact: true }).waitFor();
const nextRead = () => page.waitForResponse(response => response.url().endsWith("/api/environment/resources") && response.request().method() === "GET");
const visible = value => page.evaluate(value => {
  window.cageWindowVisible = value;
  window.dispatchEvent(new Event("cage-window-visibility"));
}, value);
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
  await panel.getByRole("alert").filter({ hasText: "保存内存回收模式失败。" }).waitFor();
  assert.equal(await mode.innerText(), "智能");
  assert.equal(await memory.inputValue(), "6");
  reject = false;
  await mode.focus();
  const before = await restart.boundingBox();
  await mode.press("End");
  await page.keyboard.press("Enter");
  await release.waitFor();
  assert.equal(await mode.evaluate(node => document.activeElement === node), true);
  assert.deepEqual(await restart.boundingBox(), before, "changing mode must not move restart");
  assert.equal(await release.isDisabled(), true, "wait for the agent to apply manual mode");
  sample = { mode: "manual", active: false, trigger: "manual", request: "old", result: "complete" };
  serverOffset = -30000;
  await usage.getByText("等待采样").waitFor();
  assert.equal(await release.isDisabled(), true, "a stale observation cannot authorize release");
  serverOffset = 60000;
  resources.observation_age_ms = 0;
  await feedback("本次回收已完成。");
  await usage.getByText("4.0 GiB").waitFor();
  assert.equal(await release.isEnabled(), true, "use the same server age despite client clock skew");

  await release.dblclick();
  await feedback("已请求回收，等待采样。");
  assert.equal(await release.isDisabled(), true);
  assert.equal(await panel.getByText("本次回收已完成。").count(), 0, "ignore the previous request's result");
  assert.equal(acceptedIDs.length, 1);
  sample = { mode: "manual", active: true, trigger: "manual", request: acceptedIDs[0], steps: 1, requested_bytes: 2 ** 30 };
  await feedback("正在回收内存…");
  assert.equal(await release.isDisabled(), true);
  sample = { ...sample, result: "restoring", restore_pending: true, acknowledged_bytes: 2 ** 30 };
  await feedback("已达到回收目标，正在恢复环境内存上限…");
  assert.equal(await release.isDisabled(), true);
  sample = { ...sample, active: false, result: "complete", restore_pending: false };
  await feedback("本次回收已完成。");
  immediateResult = "nothing_to_release";
  await release.click();
  await feedback("暂无可回收的内存。");
  immediateResult = "step_timeout";
  await release.click();
  await feedback("回收未完成，请稍后重试。");
  assert.equal(await memory.inputValue(), "6");
  assert.equal(await panel.getByRole("button", { name: "保存资源配置" }).isEnabled(), true);
  assert.deepEqual(actions, [{ mode: "smart" }, { mode: "manual" }, { mode: "manual" },
    ...acceptedIDs.map(request_id => ({ release: true, request_id }))]);
  assert.deepEqual(allocationWrites, []);

  immediateResult = null;
  await release.click();
  await feedback("已请求回收，等待采样。");
  await visible(false);
  await page.clock.fastForward(36000);
  sample = { ...sample, request: acceptedIDs[3], result: "complete" };
  holdRead = new Promise(resolve => { resume = resolve; });
  const resumed = page.waitForRequest("**/api/environment/resources");
  await visible(true);
  await resumed;
  assert.equal(await release.isDisabled(), true, "wait for a new read even after the request lifetime");
  assert.equal(await panel.getByText("回收未完成，请稍后重试。").count(), 0);
  resume();
  await feedback("本次回收已完成。");
  assert.equal(acceptedIDs.length, 4);

  await release.click();
  await feedback("已请求回收，等待采样。");
  await visible(false);
  await page.clock.fastForward(36000);
  failRead = true;
  await visible(true);
  await panel.getByRole("alert").filter({ hasText: "读取资源失败" }).waitFor();
  assert.equal(await release.isDisabled(), true, "a failed read cannot authorize a retry");
  failRead = false;
  await feedback("回收未完成，请稍后重试。");
  assert.equal(await release.isEnabled(), true, "a fresh read with no matching ID permits retry after expiry");
  sample = { ...sample, request: acceptedIDs[4], result: "restore_timeout", restore_pending: true };
  await feedback("恢复环境内存上限超时。");
  assert.equal(await release.isDisabled(), true, "a late matching result still wins while restoration is pending");
  sample = { ...sample, restore_pending: false };
  await panel.locator("button:enabled").and(release).waitFor();

  // After a quick restart the previous agent's sample is still fresh, but
  // only the running agent's sample can enable a release.
  resources.memory_reclaim_sample_current = false;
  await panel.getByRole("status").filter({ hasText: /^等待采样$/ }).waitFor();
  assert.equal(await release.isDisabled(), true, "the replaced agent's sample cannot authorize a release");
  resources.memory_reclaim_sample_current = true;
  await panel.locator("button:enabled").and(release).waitFor();

  // Request 6 completes while hidden, then another window's request replaces
  // it. The agent keeps only the latest result: unverifiable, not failed.
  await release.click();
  await feedback("已请求回收，等待采样。");
  assert.equal(acceptedIDs.length, 6);
  await visible(false);
  await page.clock.fastForward(36000);
  sample = { mode: "manual", active: false, trigger: "manual", request: "00000000000000aa", result: "complete", steps: 1 };
  await visible(true);
  await feedback("已有较新的回收请求，无法核实此前请求的结果。");
  assert.equal(await panel.getByText("回收未完成，请稍后重试。").count(), 0, "a replaced result is not a failure");
  await panel.locator("button:enabled").and(release).waitFor();

  // A second window is refused while another request is pending. Once the
  // agent reports that request, the refusal is outdated.
  pendingElsewhere = true;
  await release.click();
  const refused = panel.getByRole("alert").filter({ hasText: "已有内存回收请求等待处理。" });
  await refused.waitFor();
  sample = { ...sample, active: true, request: "00000000000000bb", result: "restoring", restore_pending: true, steps: 2 };
  await feedback("已达到回收目标，正在恢复环境内存上限…");
  assert.equal(await refused.count(), 0, "the outdated conflict no longer covers the agent's progress");
  assert.equal(await release.isDisabled(), true);
  // The agent publishes the result before it removes the reservation: the
  // queue notice stays until then and goes once it is removed, even though
  // the sample itself does not change.
  sample = { ...sample, active: false, result: "complete", restore_pending: false };
  await feedback("已有内存回收请求等待处理。");
  assert.equal(await release.isDisabled(), true, "the reservation is still held");
  pendingElsewhere = false;
  blocker = "";
  await feedback("本次回收已完成。");
  await panel.locator("button:enabled").and(release).waitFor();
  assert.equal(await panel.getByText("已有内存回收请求等待处理。").count(), 0);

  // This page last saw request bb. Before its next poll another window's
  // request dd is published, and this click is accepted after it: 1 → 3 → 2 → 3.
  publishedElsewhere = { mode: "manual", active: false, trigger: "manual", request: "00000000000000dd", result: "complete", steps: 1 };
  await release.click();
  await feedback("已请求回收，等待采样。");
  assert.equal(acceptedIDs.length, 7);
  assert.equal(await release.isDisabled(), true, "the cached read cannot clear the accepted request");
  const earlierResult = nextRead();
  resumeRead();
  await (await earlierResult).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await panel.getByText("已有较新的回收请求，无法核实此前请求的结果。").count(), 0, "a request published before this one does not replace it");
  assert.equal(await panel.getByText("已请求回收，等待采样。", { exact: true }).count(), 1);
  assert.equal(await release.isDisabled(), true, "still waiting for this request");
  sample = { ...sample, request: acceptedIDs[6] };
  await feedback("本次回收已完成。");
  await panel.locator("button:enabled").and(release).waitFor();

  // The sample expired just as the click arrived. Two later samples report
  // the same process, request and state at new times: the refusal is outdated.
  refuseSample = true;
  await release.click();
  const waitSample = panel.getByRole("alert").filter({ hasText: "请等待当前回收结束或新的内存采样。" });
  await waitSample.waitFor();
  refuseSample = false;
  const firstRead = nextRead();
  resumeRead();
  await (await firstRead).finished();
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await waitSample.count(), 0, "a new sample outdates a wait for a new sample");
  await feedback("本次回收已完成。");
  assert.equal(await release.isEnabled(), true);
  assert.equal(acceptedIDs.length, 7, "the refused click was not accepted");

  // The operation lock clears without the agent changing reclaim state.
  operationBusy = true;
  await release.click();
  const occupied = panel.getByRole("alert").filter({ hasText: "另一个操作仍在进行，请稍候" });
  await occupied.waitFor();
  operationBusy = false;
  // Successful reads while the lock is still held keep the button disabled.
  const heldRead = nextRead();
  resumeRead();
  await (await heldRead).finished();
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await occupied.count(), 1, "a read under the held lock keeps the refusal");
  assert.equal(await release.isDisabled(), true, "the held lock keeps the button disabled");
  blocker = "";
  await occupied.waitFor({ state: "hidden" });
  await feedback("本次回收已完成。");
  assert.equal(await release.isEnabled(), true);

  // Accept the click but drop the POST response. The first poll still
  // reports a different window's completed request, unseen by this page.
  publishedElsewhere = { ...sample, request: "00000000000000ee" };
  loseReply = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  loseReply = false;
  const otherResult = nextRead();
  resumeRead();
  await (await otherResult).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await release.isDisabled(), true, "a different ID cannot acknowledge a lost reply");
  await feedback("已请求回收，等待采样。");
  sample = { ...sample, request: acceptedIDs[7], result: "nothing_to_release" };
  await feedback("暂无可回收的内存。");
  assert.equal(await release.isEnabled(), true);
  assert.equal(acceptedIDs.length, 8, "no automatic resubmission after losing a reply");

  // This page sees its own request in recovery and misses its result: the
  // next sample already shows another window's completed request. That is
  // not this page's result, with or without the POST reply.
  for (const [lose, other] of [[false, "00000000000000f1"], [true, "00000000000000f2"]]) {
    loseReply = lose;
    await release.click();
    await feedback("已请求回收，等待采样。");
    loseReply = false;
    sample = { mode: "manual", active: true, trigger: "manual", request: acceptedIDs.at(-1), result: "restoring", restore_pending: true, steps: 1 };
    await feedback("已达到回收目标，正在恢复环境内存上限…");
    assert.equal(await release.isDisabled(), true);
    sample = { mode: "manual", active: false, trigger: "manual", request: other, result: "complete", steps: 1 };
    await feedback("已有较新的回收请求，无法核实此前请求的结果。");
    assert.equal(await panel.getByText("本次回收已完成。").count(), 0, "another window's result is not this page's");
    await panel.locator("button:enabled").and(release).waitFor();
  }

  // Its own recovery outlasting the request lifetime is still tracked: no
  // retry and no "cannot confirm" while the agent reports it in progress.
  loseReply = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  loseReply = false;
  sample = { mode: "manual", active: true, trigger: "manual", request: acceptedIDs.at(-1), result: "restoring", restore_pending: true, steps: 1 };
  await feedback("已达到回收目标，正在恢复环境内存上限…");
  await visible(false);
  await page.clock.fastForward(36000);
  sample = { ...sample, active: false, result: "restore_timeout" };
  await visible(true);
  await feedback("恢复环境内存上限超时。");
  assert.equal(await release.isDisabled(), true, "recovery is still pending");
  assert.equal(await panel.getByText("暂时无法确认").count(), 0, "a tracked request does not expire");
  sample = { ...sample, restore_pending: false };
  await panel.locator("button:enabled").and(release).waitFor();
  await feedback("恢复环境内存上限超时。");

  // A 502 does not tell whether the handler accepted the request: no
  // refusal and no immediate retry, until its ID or its lifetime decides.
  gatewayError = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  gatewayError = false;
  assert.equal(await panel.getByRole("alert").count(), 0, "a gateway error is not a refusal");
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await release.isDisabled(), true, "a read without this request cannot allow a retry");
  sample = { ...sample, request: acceptedIDs.at(-1), result: "complete", restore_pending: false };
  await feedback("本次回收已完成。");
  await panel.locator("button:enabled").and(release).waitFor();
  gatewayError = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  gatewayError = false;
  await visible(false);
  await page.clock.fastForward(36000);
  // The outcome of the old click is uncertain, but the reason a new
  // release is currently blocked is known.
  blocker = "memory-reclaim-invalid";
  await visible(true);
  await panel.getByRole("alert").filter({ hasText: invalidMessage }).waitFor();
  assert.equal(await release.isDisabled(), true);
  assert.equal(await panel.getByText("暂时无法确认").count(), 0);
  blocker = "";
  await feedback("暂时无法确认");
  await panel.locator("button:enabled").and(release).waitFor();
  assert.equal(acceptedIDs.length, 13, "each click was sent exactly once");

  // Another window switched to standard just before this click and back to
  // manual before the next sample: later reads report the very same state,
  // and only the refusal's code tells that its reason is gone.
  modeElsewhere = true;
  await release.click();
  const modeRefusal = panel.getByRole("alert").filter({ hasText: "请在环境运行时选择手动回收。" });
  await modeRefusal.waitFor();
  modeElsewhere = false;
  resumeRead();
  await modeRefusal.waitFor({ state: "hidden" });
  await panel.locator("button:enabled").and(release).waitFor();

  // Something other than a request file holds the reservation: explained,
  // no release while it remains, and everything works again once it is gone.
  invalidReservation = true;
  await release.click();
  const invalid = panel.getByRole("alert").filter({ hasText: invalidMessage });
  await invalid.waitFor();
  invalidReservation = false;
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await invalid.count(), 1, "the anomaly is still reported");
  assert.equal(await release.isDisabled(), true, "no release while the anomaly remains");
  blocker = "";
  await invalid.waitFor({ state: "hidden" });
  await panel.locator("button:enabled").and(release).waitFor();
  assert.equal(acceptedIDs.length, 13, "refused clicks were not accepted");

  // The settings page unmounts on every other section. This window's own
  // request is still tracked when it comes back.
  const section = name => page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name, exact: true }).click();
  const leave = async () => {
    await section("外观");
    await memory.waitFor({ state: "detached" });
  };
  // A 502 may follow an accepted request: no retry and no earlier result.
  gatewayError = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  gatewayError = false;
  await leave();
  await section("环境与恢复");
  await feedback("已请求回收，等待采样。");
  // Closing the entire dialog must keep the same window's request, too.
  await page.keyboard.press("Escape");
  await panel.waitFor({ state: "detached" });
  await open();
  await feedback("已请求回收，等待采样。");
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await release.isDisabled(), true, "a page shown again keeps waiting for its own request");
  assert.equal(await panel.getByText("本次回收已完成。").count(), 0, "the previous result is not this request's");
  sample = { ...sample, request: acceptedIDs.at(-1), result: "complete" };
  await feedback("本次回收已完成。");
  await panel.locator("button:enabled").and(release).waitFor();
  // Seen in recovery, then replaced by another window while away: that
  // result is not this page's, even without the POST reply.
  loseReply = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  loseReply = false;
  sample = { mode: "manual", active: true, trigger: "manual", request: acceptedIDs.at(-1), result: "restoring", restore_pending: true, steps: 1 };
  await feedback("已达到回收目标，正在恢复环境内存上限…");
  await leave();
  sample = { mode: "manual", active: false, trigger: "manual", request: "00000000000000f4", result: "complete", steps: 1 };
  await section("环境与恢复");
  await feedback("已有较新的回收请求，无法核实此前请求的结果。");
  assert.equal(await panel.getByText("本次回收已完成。").count(), 0, "another window's result is not this page's");
  await panel.locator("button:enabled").and(release).waitFor();
  // Left while the POST was in flight: its reply still belongs to this page.
  let answer;
  holdReply = new Promise(resolve => { answer = resolve; });
  const posted = page.waitForResponse(response => response.url().endsWith("/api/environment/resources/reclaim"));
  await release.click();
  await leave();
  answer();
  await (await posted).finished();
  await section("环境与恢复");
  await feedback("已请求回收，等待采样。");
  assert.equal(await release.isDisabled(), true, "a reply received while the page was closed is kept");
  assert.equal(await panel.getByText("已有较新的回收请求，无法核实此前请求的结果。").count(), 0);
  sample = { ...sample, request: acceptedIDs.at(-1), result: "nothing_to_release" };
  await feedback("暂无可回收的内存。");
  await panel.locator("button:enabled").and(release).waitFor();
  assert.equal(acceptedIDs.length, 16, "each click was sent exactly once");
  // Restore the unsaved allocation the page dropped on leaving.
  await memory.fill("6");

  // With the reply lost, another window's recovery and its timeout come
  // first. A mode save failing meanwhile outlives this page's own result.
  loseReply = true;
  await release.click();
  await feedback("已请求回收，等待采样。");
  loseReply = false;
  sample = { mode: "manual", active: true, trigger: "manual", request: "00000000000000f3", result: "restoring", restore_pending: true, steps: 1 };
  await feedback("已达到回收目标，正在恢复环境内存上限…");
  sample = { ...sample, active: false, result: "restore_timeout" };
  await feedback("恢复环境内存上限超时。");
  assert.equal(await release.isDisabled(), true);
  reject = true;
  await chooseInline(mode, "smart");
  const failedDuringRelease = panel.getByRole("alert").filter({ hasText: "保存内存回收模式失败。" });
  await failedDuringRelease.waitFor();
  reject = false;
  sample = { mode: "manual", active: false, trigger: "manual", request: acceptedIDs.at(-1), result: "complete", steps: 1 };
  await panel.locator("button:enabled").and(release).waitFor();
  await (await nextRead()).finished();
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await failedDuringRelease.count(), 1, "the release's result does not clear a save error");
  assert.equal(await mode.innerText(), "手动");

  // A smart pass interrupted by the switch to manual still holds the release
  // until the guest confirms the full budget, and the page says why.
  sample = { mode: "manual", active: false, trigger: "host_warning", result: "mode_changed", restore_pending: true, steps: 2 };
  await feedback("本次回收已停止，正在恢复环境内存上限…");
  assert.equal(await release.isDisabled(), true, "a pending recovery blocks release with an explanation");
  sample = { ...sample, result: "restore_timeout" };
  await feedback("恢复环境内存上限超时。");
  assert.equal(await release.isDisabled(), true);
  sample = { ...sample, restore_pending: false };
  await panel.locator("button:enabled").and(release).waitFor();
  assert.equal(await panel.getByText("恢复环境内存上限超时。").count(), 0, "a finished smart pass stays quiet in manual mode");
  // A failed save is not outdated by later samples.
  reject = true;
  await chooseInline(mode, "smart");
  const saveFailed = panel.getByRole("alert").filter({ hasText: "保存内存回收模式失败。" });
  await saveFailed.waitFor();
  reject = false;
  sample = { ...sample, request: "00000000000000cc", trigger: "manual", result: "complete" };
  for (let reads = 0; reads < 2; reads++) {
    await (await page.waitForResponse(response => response.url().endsWith("/api/environment/resources") && response.request().method() === "GET")).finished();
  }
  await page.evaluate(() => new Promise(requestAnimationFrame));
  assert.equal(await saveFailed.count(), 1, "save errors stay until the next action");
  await chooseInline(mode, "smart");
  await mode.getByText("智能", { exact: true }).waitFor();
  sample = { mode: "smart", active: false, trigger: "manual", request: acceptedIDs[4], result: "step_timeout", restore_pending: true, steps: 1 };
  await feedback("本次回收已停止，正在恢复环境内存上限…");
  sample = { mode: "manual", active: false, trigger: "manual", request: acceptedIDs[4], result: "restore_timeout" };
  await chooseInline(mode, "manual");
  await release.waitFor();

  sample = undefined;
  resources.memory_reclaim_restart_required = true;
  await feedback("请重启环境以应用内存回收模式。");
  await chooseInline(mode, "smart");
  await mode.getByText("智能", { exact: true }).waitFor();
  await chooseInline(mode, "manual");
  await release.waitFor();
  assert.equal(await release.isDisabled(), true);
  assert.equal(await panel.getByText(/无需重启/).count(), 0);
  assert.equal(await restart.isEnabled(), true);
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
  console.log("Memory reclaim: modes, stale polls, draft isolation, one-shot feedback, request order, refusal reasons, mode switches elsewhere, invalid reservations, blockers, tracked recovery across page visits, replaced results, gateway errors, failures and unsupported runtimes passed.");
} finally { await browser.close(); }
