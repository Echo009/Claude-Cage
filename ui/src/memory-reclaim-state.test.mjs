import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { reclaimFeedback, showsReclaimFeedback } from "./memory-reclaim-state.mjs";

const tr = text => text;
const read = path => readFileSync(new URL(path, import.meta.url), "utf8");
const restoringAfterStop = "本次回收已停止，正在恢复环境内存上限…";
const interruptions = ["host_pressure_ended", "guest_use_grew", "guest_pressure", "below_guest_need",
  "step_timeout", "deadline", "set_failed", "probe_failed", "mode_changed"];

test("an interrupted pass that still waits for the full budget says so instead of stopped or failed", () => {
  for (const result of interruptions) {
    const sample = { mode: "manual", active: false, trigger: "manual", result, restore_pending: true, steps: 1 };
    assert.equal(reclaimFeedback(sample, tr), restoringAfterStop, result);
    assert.notEqual(reclaimFeedback({ ...sample, restore_pending: false }, tr), restoringAfterStop, result);
  }
  const timedOut = { active: false, trigger: "host_warning", result: "restore_timeout", restore_pending: true };
  assert.equal(reclaimFeedback(timedOut, tr), "恢复环境内存上限超时。");
  assert.equal(reclaimFeedback({ ...timedOut, restore_pending: false }, tr), "恢复环境内存上限超时。", "a late recovery keeps the timeout");
  assert.equal(reclaimFeedback({ active: true, result: "restoring", restore_pending: true }, tr), "已达到回收目标，正在恢复环境内存上限…");
  assert.equal(reclaimFeedback({ active: true }, tr), "正在回收内存…");
  assert.equal(reclaimFeedback({ active: false, result: "complete" }, tr), "本次回收已完成。");
  assert.equal(reclaimFeedback({ active: false, result: "host_pressure_ended" }, tr), "本次回收已停止。");
  assert.equal(reclaimFeedback({ active: false, result: "step_timeout" }, tr), "回收未完成，请稍后重试。");
  assert.equal(reclaimFeedback({ active: false }, tr), "");
});

test("a pending recovery or active pass is explained in every mode, whatever started it", () => {
  const smartPass = { mode: "manual", active: false, trigger: "host_warning", result: "mode_changed", restore_pending: true };
  const manualPass = { mode: "smart", active: false, trigger: "manual", result: "mode_changed", restore_pending: true };
  for (const mode of ["manual", "smart", "standard"]) {
    assert.equal(showsReclaimFeedback(mode, { ...smartPass, mode }), true, mode);
    assert.equal(showsReclaimFeedback(mode, { ...manualPass, mode }), true, mode);
    assert.equal(showsReclaimFeedback(mode, { mode, active: true, trigger: "host_warning" }), true, mode);
    assert.equal(showsReclaimFeedback(mode, { mode, trigger: "manual", result: "restore_timeout", restore_pending: true }), true, mode);
  }
  // A finished pass is reported only by the mode that runs that kind of pass.
  assert.equal(showsReclaimFeedback("manual", { ...smartPass, restore_pending: false }), false);
  assert.equal(showsReclaimFeedback("smart", { ...manualPass, restore_pending: false }), false);
  assert.equal(showsReclaimFeedback("standard", { trigger: "host_warning", result: "complete" }), false);
  assert.equal(showsReclaimFeedback("manual", { trigger: "manual", result: "complete" }), true);
  assert.equal(showsReclaimFeedback("smart", { trigger: "host_warning", result: "complete" }), true);
  assert.equal(showsReclaimFeedback("manual", undefined), false);
});

test("the resources panel uses the shared reclaim feedback", () => {
  const source = read("./resources.jsx");
  assert.match(source, /from "\.\/memory-reclaim-state\.mjs"/);
  assert.match(source, /ready && showsReclaimFeedback\(mode, sample\)/);
  assert.doesNotMatch(source, /function reclaimFeedback/);
});
