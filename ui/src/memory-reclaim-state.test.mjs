import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { emptyReclaimMemory, invalidReservationMessage, observationIsFresh, reclaimFeedback, reclaimReducer, reclaimView,
  refusedRelease, releaseOutcomeUnknown, showsReclaimFeedback } from "./memory-reclaim-state.mjs";

const tr = text => text;
const restoringAfterStop = "本次回收已停止，正在恢复环境内存上限…";
const interruptions = ["host_pressure_ended", "guest_use_grew", "guest_pressure", "below_guest_need",
  "step_timeout", "deadline", "set_failed", "probe_failed", "mode_changed"];

// Responses of the real Go handlers, recorded by
// TestMemoryReclaimResponsesForInterface in internal/workbench.
const { steps } = JSON.parse(readFileSync(new URL("../../internal/workbench/testdata/memory-reclaim-responses.json", import.meta.url), "utf8"));
const step = name => {
  const found = steps.find(candidate => candidate.name === name);
  assert.ok(found, `missing fixture step ${name}`);
  return found;
};

// Replay the real UI events against the same reducer as the settings panel.
function reclaimWindow() {
  let state = emptyReclaimMemory;
  let last;
  const send = event => { state = reclaimReducer(state, event); };
  return {
    read(name, now, change = sample => sample, observedAt, busy = false) {
      const { resources } = step(name);
      const observation = { ...resources.observation, memory_reclaim: change(resources.observation.memory_reclaim) };
      if (observedAt) observation.observed_at = observation.updated_at = observedAt;
      const data = { ...resources, observation, readStartedAt: now };
      const render = () => reclaimView({ data, running: true, busy, fresh: observationIsFresh(data, now), ...state }, tr);
      const view = render();
      send({ type: "poll", source: state, ...view });
      last = { data, view: render() };
      assert.equal(reclaimReducer(state, { type: "poll", source: state, ...last.view }), state, "the render must settle");
      return { canRelease: last.view.canRelease, shown: last.view.alert || last.view.feedback, error: state.error };
    },
    release(reply, sentAt, now = sentAt, requestID = reply.request) {
      assert.equal(last.view.canRelease, true, "the button was disabled");
      const body = { release: true, request_id: requestID };
      send({ type: "submit", body });
      const response = reply.status === 200 ? { reply } : { error: { ...reply, message: reply.error } };
      send({ type: "reply", body, ...response, sentAt, now, observation: last.data.observation });
    },
    failSave(message) {
      const body = { mode: "smart" };
      send({ type: "submit", body });
      send({ type: "reply", body, error: { status: 500, message } });
    },
  };
}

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

test("a refused release is outdated once the agent reports another state; save errors stay", () => {
  const second = reclaimWindow();
  second.read("idle", 1000);
  second.release(step("pending_elsewhere").release, 1000);
  assert.deepEqual(second.read("pending_elsewhere", 5000), { canRelease: false, shown: "已有内存回收请求等待处理。", error: "已有内存回收请求等待处理。" },
    "nothing changed yet: the refusal still applies");
  assert.deepEqual(second.read("restoring", 9000), { canRelease: false, shown: "已达到回收目标，正在恢复环境内存上限…", error: "" });
  assert.deepEqual(second.read("complete", 13000), { canRelease: true, shown: "本次回收已完成。", error: "" });
  second.release(step("complete").release, 13000);

  const saving = reclaimWindow();
  saving.read("idle", 0);
  saving.failSave("保存内存回收模式失败。");
  assert.equal(saving.read("restoring", 4000).error, "保存内存回收模式失败。");
  assert.equal(saving.read("current_agent_sample", 8000).error, "保存内存回收模式失败。");
});

test("a result replaced by a newer request is unverifiable, not failed, and current progress comes first", () => {
  const first = reclaimWindow();
  first.read("idle", 0);
  first.release(step("idle").release, 0);
  assert.equal(first.read("idle", 1000).shown, "已请求回收，等待采样。");
  // Hidden while its request completed and another window's replaced it.
  const late = 40000;
  assert.deepEqual(first.read("newer_request_complete", late), { canRelease: true, shown: "已有较新的回收请求，无法核实此前请求的结果。", error: "" });
  assert.equal(first.read("newer_request_complete", late + 4000).shown, "已有较新的回收请求，无法核实此前请求的结果。");

  const progress = reclaimWindow();
  progress.read("idle", 0);
  progress.release(step("idle").release, 0);
  const other = sample => ({ ...sample, request: "00000000000000ff" });
  assert.deepEqual(progress.read("restoring", late, other), { canRelease: false, shown: "已达到回收目标，正在恢复环境内存上限…", error: "" });
  assert.equal(progress.read("complete", late + 4000, other).shown, "已有较新的回收请求，无法核实此前请求的结果。");
  // The panel speaks for the latest request again once another one appears.
  assert.equal(progress.read("newer_request_complete", late + 8000).shown, "本次回收已完成。");

  // Its own result, even late, is still reported as its own.
  const own = reclaimWindow();
  own.read("idle", 0);
  own.release(step("idle").release, 0);
  assert.equal(own.read("complete", late).shown, "本次回收已完成。");
});

test("a release accepted after another window's unseen request waits for its own result (1 → 3 → 2 → 3)", () => {
  // Window A last saw request 1. Before its next poll, window B's request 2
  // was published; A's click is accepted as request 3 after it.
  const accepted = step("complete").release;
  assert.equal(step("idle").resources.observation.memory_reclaim.request, "0000000000000001");
  assert.deepEqual([accepted.request, accepted.previous], ["0000000000000003", step("complete").resources.observation.memory_reclaim.request]);
  const a = reclaimWindow();
  a.read("idle", 0);
  a.release(accepted, 1000, 1100);
  assert.deepEqual(a.read("idle", 0), { canRelease: false, shown: "已请求回收，等待采样。", error: "" },
    "the render immediately after POST still has the cached read of request 1");
  assert.deepEqual(a.read("complete", 2000), { canRelease: false, shown: "已请求回收，等待采样。", error: "" },
    "request 2 was published before request 3, so it neither answers nor replaces it");
  assert.deepEqual(a.read("newer_request_complete", 6000), { canRelease: true, shown: "本次回收已完成。", error: "" });

  // Request 3 never shows up: after its lifetime a retry is offered.
  const lost = reclaimWindow();
  lost.read("idle", 0);
  lost.release(accepted, 0);
  assert.deepEqual(lost.read("complete", 36000), { canRelease: true, shown: "回收未完成，请稍后重试。", error: "" });
});

test("a refusal is outdated by its own reason: a wait for a sample by any new sample, a pending request by its result", () => {
  const refused = step("sample_expired_on_arrival").release;
  assert.deepEqual([refused.status, refused.recovery], [409, "memory-reclaim-sample"]);
  const panel = reclaimWindow();
  assert.equal(panel.read("sample_expired_on_arrival", 0).canRelease, true);
  // The reason is a code: the message may be translated.
  const message = "Attendez la fin de la libération en cours ou la prochaine mesure de mémoire.";
  panel.release({ ...refused, error: message }, 9900);
  assert.equal(panel.read("sample_expired_on_arrival", 9950).shown, message, "the sample it was refused against");
  // Two later samples with new times; process, request and state unchanged.
  for (const [now, observedAt] of [[13000, "2026-01-01T00:00:04Z"], [17000, "2026-01-01T00:00:08Z"]]) {
    assert.deepEqual(panel.read("same_state_new_sample", now, undefined, observedAt), { canRelease: true, shown: "本次回收已完成。", error: "" }, observedAt);
  }
  const accepted = step("same_state_new_sample").release;
  assert.equal(accepted.status, 200, "the handler accepts a release on that sample");
  panel.release(accepted, 17000);
  assert.equal(panel.read("same_state_new_sample", 18000, undefined, "2026-01-01T00:00:12Z").shown, "已请求回收，等待采样。");

  // A request pending elsewhere still applies to a new sample in the same state.
  const elsewhere = reclaimWindow();
  elsewhere.read("idle", 0);
  assert.equal(step("pending_elsewhere").release.recovery, "memory-reclaim-pending");
  elsewhere.release(step("pending_elsewhere").release, 0);
  assert.equal(elsewhere.read("pending_elsewhere", 4000, undefined, "2026-01-01T00:00:04Z").error, "已有内存回收请求等待处理。");
});

test("a lost POST response can only be confirmed by the ID sent with that click", () => {
  const ownID = step("complete").release.request;
  const lost = reclaimWindow();
  lost.read("idle", 0);
  lost.release({ error: "操作失败" }, 500, 1000, ownID);
  const waiting = { canRelease: false, shown: "已请求回收，等待采样。", error: "" };
  assert.deepEqual(lost.read("idle", 0), waiting);
  assert.deepEqual(lost.read("complete", 4000), waiting, "another window's completion cannot acknowledge this click");
  assert.deepEqual(lost.read("newer_request_complete", 8000), { canRelease: true, shown: "本次回收已完成。", error: "" });

  const missing = reclaimWindow();
  missing.read("idle", 0);
  missing.release({ error: "操作失败" }, 500, 1000, ownID);
  assert.deepEqual(missing.read("complete", 35999), waiting);
  assert.deepEqual(missing.read("complete", 36000), { canRelease: true, shown: "暂时无法确认", error: "" });
});

test("another window's recovery stays visible across a lost reply and the retry deadline", () => {
  const panel = reclaimWindow();
  panel.read("idle", 0);
  panel.release({ error: "操作失败" }, 500, 1000, step("complete").release.request);
  assert.deepEqual(panel.read("restoring", 4000), { canRelease: false, shown: "已达到回收目标，正在恢复环境内存上限…", error: "" });
  const timedOut = sample => ({ ...sample, active: false, restore_pending: true, result: "restore_timeout" });
  assert.deepEqual(panel.read("restoring", 40000, timedOut), { canRelease: false, shown: "恢复环境内存上限超时。", error: "" });
  assert.equal(panel.read("complete", 45000).shown, "暂时无法确认");
  assert.equal(panel.read("newer_request_complete", 49000).shown, "本次回收已完成。");
});

test("a rejected target reports restore timeout without enabling a new release", () => {
  const data = structuredClone(step("restoring").resources);
  data.observation.error = "调整环境内存失败";
  Object.assign(data.observation.memory_reclaim, { active: false, result: "restore_timeout" });
  const view = fresh => reclaimView({ data, running: true, fresh }, tr);
  assert.equal(view(true).feedback, "恢复环境内存上限超时。");
  assert.equal(view(true).canRelease, false);
  assert.equal(view(false).feedback, "等待采样");
});

test("a later save error outlives the pending release", () => {
  const panel = reclaimWindow();
  panel.read("idle", 0);
  panel.release(step("idle").release, 100);
  panel.failSave("保存内存回收模式失败。");
  assert.equal(panel.read("complete", 5000).error, "保存内存回收模式失败。");

  // Also when the save fails while the request is already in recovery.
  const tracked = reclaimWindow();
  tracked.read("idle", 0);
  tracked.release(step("idle").release, 100);
  tracked.read("restoring", 4000);
  tracked.failSave("保存内存回收模式失败。");
  assert.equal(tracked.read("restoring", 8000).error, "保存内存回收模式失败。");
  assert.deepEqual(tracked.read("complete", 12000), { canRelease: true, shown: "保存内存回收模式失败。", error: "保存内存回收模式失败。" });
});

test("a request seen in progress is tracked to its own result; a missed result replaced by another window is unverifiable", () => {
  const own = step("idle").release;
  assert.deepEqual([own.request, step("restoring").resources.observation.memory_reclaim.request], ["0000000000000002", "0000000000000002"]);
  for (const [label, reply] of [["receipt", own], ["lost reply", { error: "操作失败" }], ["gateway", { status: 502, error: "Bad Gateway" }]]) {
    const panel = reclaimWindow();
    panel.read("idle", 0);
    panel.release(reply, 500, 1000, own.request);
    assert.deepEqual(panel.read("restoring", 4000), { canRelease: false, shown: "已达到回收目标，正在恢复环境内存上限…", error: "" }, label);
    // Its final result was missed: the next sample already shows another
    // window's request completed. That is not this window's result.
    const replaced = { canRelease: true, shown: "已有较新的回收请求，无法核实此前请求的结果。", error: "" };
    assert.deepEqual(panel.read("newer_request_complete", 8000), replaced, label);
    assert.deepEqual(panel.read("newer_request_complete", 12000), replaced, label);
  }

  // A recovery outlasting the request lifetime neither expires nor offers a
  // retry; its own late result is still reported as its own.
  const slow = reclaimWindow();
  slow.read("idle", 0);
  slow.release({ error: "操作失败" }, 500, 1000, own.request);
  slow.read("restoring", 4000);
  const timedOut = sample => ({ ...sample, active: false, restore_pending: true, result: "restore_timeout" });
  assert.deepEqual(slow.read("restoring", 40000, timedOut), { canRelease: false, shown: "恢复环境内存上限超时。", error: "" });
  assert.deepEqual(slow.read("restoring", 44000, timedOut), { canRelease: false, shown: "恢复环境内存上限超时。", error: "" });
  const lateRecovery = sample => ({ ...sample, result: "restore_timeout" });
  assert.deepEqual(slow.read("complete", 48000, lateRecovery), { canRelease: true, shown: "恢复环境内存上限超时。", error: "" });
  assert.equal(slow.read("newer_request_complete", 52000).shown, "本次回收已完成。", "after its own result the panel follows the agent again");
});

test("a release answered by a 5xx may have been accepted: no retry until its ID or lifetime decides", () => {
  for (const status of [500, 502, 503, 504, undefined]) assert.equal(releaseOutcomeUnknown({ status }), true, String(status));
  for (const status of [400, 401, 409, 423]) assert.equal(releaseOutcomeUnknown({ status }), false, String(status));
  const own = step("idle").release.request;
  const gateway = { status: 502, error: "Bad Gateway" };
  const waiting = { canRelease: false, shown: "已请求回收，等待采样。", error: "" };
  const panel = reclaimWindow();
  panel.read("idle", 0);
  panel.release(gateway, 500, 1000, own);
  assert.deepEqual(panel.read("idle", 0), waiting, "the cached read right after the reply");
  assert.deepEqual(panel.read("idle", 4000), waiting, "a new read without the request is no refusal");
  assert.deepEqual(panel.read("complete", 8000), { canRelease: true, shown: "本次回收已完成。", error: "" }, "the agent had accepted it");

  const never = reclaimWindow();
  never.read("idle", 0);
  never.release(gateway, 500, 1000, own);
  assert.deepEqual(never.read("idle", 35999), waiting);
  assert.deepEqual(never.read("idle", 36000), { canRelease: true, shown: "暂时无法确认", error: "" });

  // A refusal by the handler itself still applies at once and is shown.
  const refused = reclaimWindow();
  refused.read("idle", 0);
  refused.release({ status: 400, error: "无法提交内存回收请求。" }, 500);
  assert.deepEqual(refused.read("idle", 4000), { canRelease: true, shown: "无法提交内存回收请求。", error: "无法提交内存回收请求。" });
});

test("a published result can outlive its reservation without changing the sample", () => {
  const panel = reclaimWindow();
  panel.read("complete", 0);
  const reserved = step("published_still_reserved");
  const free = step("newer_request_complete");
  assert.deepEqual(reserved.resources.observation, free.resources.observation);
  assert.equal(reserved.resources.memory_reclaim_blocker, "memory-reclaim-pending");
  assert.equal(free.resources.memory_reclaim_blocker, "");
  panel.release(reserved.release, 1000);
  assert.equal(panel.read("published_still_reserved", 5000).canRelease, false);
  assert.deepEqual(panel.read("newer_request_complete", 9000), { canRelease: true, shown: "本次回收已完成。", error: "" });
});

test("an operation-busy refusal clears on a new idle read even when the sample has not changed", () => {
  const panel = reclaimWindow();
  panel.read("operation_rejected", 0);
  const refusal = { ...step("operation_rejected").release, error: "Operation busy" };
  assert.equal(refusal.recovery, "memory-reclaim-busy");
  panel.release(refusal, 1000, 1100);
  assert.equal(panel.read("idle", 0).error, refusal.error, "cached read");
  assert.deepEqual(panel.read("operation_still_busy", 3000), { canRelease: false, shown: refusal.error, error: refusal.error });
  assert.equal(panel.read("idle", 4000, undefined, undefined, true).error, refusal.error, "job still running");
  assert.deepEqual(panel.read("idle", 8000), { canRelease: true, shown: "本次回收已完成。", error: "" });
});

test("a refusal for a mode switched away and back clears on a later read in manual mode, never past a lock or queue", () => {
  const before = step("mode_switched_elsewhere");
  const back = step("mode_switched_back");
  const refused = before.release;
  assert.deepEqual([refused.status, refused.recovery], [409, "memory-reclaim-mode"]);
  assert.deepEqual(back.resources, before.resources, "the next reads report the very same state");
  assert.equal(back.release.status, 200, "the handler accepts a release again");
  const panel = reclaimWindow();
  assert.equal(panel.read("mode_switched_elsewhere", 0).canRelease, true);
  // The reason is a code: the message may be translated.
  const message = "Démarrez l’environnement et choisissez la libération manuelle de mémoire.";
  panel.release({ ...refused, error: message }, 1000);
  assert.equal(panel.read("mode_switched_elsewhere", 900).error, message, "a read started before the refusal");
  assert.equal(panel.read("mode_switched_back", 2000, undefined, undefined, true).canRelease, false, "an operation still running");
  for (const [now, observedAt] of [[4000, "2026-01-01T00:00:04Z"], [8000, "2026-01-01T00:00:08Z"]]) {
    assert.deepEqual(panel.read("mode_switched_back", now, undefined, observedAt), { canRelease: true, shown: "本次回收已完成。", error: "" }, observedAt);
  }
  // A queued request still blocks the button after the refusal is outdated.
  const conflict = refusedRelease(refused.recovery, before.resources.observation, 1000);
  const queued = reclaimView({ data: { ...back.resources, memory_reclaim_blocker: "memory-reclaim-pending", readStartedAt: 2000 },
    running: true, busy: false, fresh: true, pending: null, conflict, unverified: null }, tr);
  assert.deepEqual([queued.conflictResolved, queued.canRelease, queued.feedback], [true, false, "已有内存回收请求等待处理。"]);
});

test("a reservation that is not a request file is explained, blocks release and clears once it is gone", () => {
  const invalid = step("reservation_not_a_file");
  assert.equal(invalid.resources.memory_reclaim_blocker, "memory-reclaim-invalid");
  assert.deepEqual([invalid.release.status, invalid.release.recovery, invalid.release.error], [409, "memory-reclaim-invalid", invalidReservationMessage]);
  assert.deepEqual(reclaimWindow().read("reservation_not_a_file", 0), { canRelease: false, shown: invalidReservationMessage, error: "" });
  // A window that read the state before the directory appeared.
  const panel = reclaimWindow();
  assert.equal(panel.read("mode_switched_back", 0).canRelease, true);
  panel.release(invalid.release, 1000);
  assert.deepEqual(panel.read("reservation_not_a_file", 2000), { canRelease: false, shown: invalidReservationMessage, error: invalidReservationMessage });
  assert.equal(step("reservation_restored").resources.memory_reclaim_blocker, "");
  assert.deepEqual(panel.read("reservation_restored", 3000), { canRelease: true, shown: "本次回收已完成。", error: "" });
  assert.equal(step("reservation_restored").release.status, 200);
});

test("window state stays local, rejects stale events and returns to the empty state after completion", () => {
  const reply = step("idle").release;
  const body = { release: true, request_id: reply.request };
  const sent = reclaimReducer(emptyReclaimMemory, { type: "submit", body });
  const response = { type: "reply", body, reply, sentAt: 0, now: 1 };
  assert.equal(reclaimReducer(emptyReclaimMemory, response), emptyReclaimMemory, "a new owner ignores late replies");
  const waiting = reclaimReducer(sent, response);
  assert.equal(waiting.pending.id, reply.request);
  const observed = reclaimReducer(waiting, { type: "poll", source: waiting, seen: true, unverified: null });
  assert.equal(observed.pending.seen, true);
  assert.equal(reclaimReducer(observed, { type: "poll", source: waiting, settled: true }), observed);
  assert.equal(reclaimReducer(observed, { type: "poll", source: observed, settled: true, unverified: null }), emptyReclaimMemory);
});

test("reservation failures are visible independently of the request outcome and of a pending recovery", () => {
  for (const status of [undefined, 500, 502, 503, 504]) {
    const panel = reclaimWindow();
    panel.read("idle", 0);
    panel.release({ status, error: "gateway" }, 100, 200, step("idle").release.request);
    for (const at of [500, 35199, 35200, 60000]) {
      const view = panel.read("reservation_not_a_file", at);
      assert.equal(view.canRelease, false);
      assert.equal(view.shown, invalidReservationMessage);
    }
    assert.equal(panel.read("reservation_restored", 65000).canRelease, true);
    assert.equal(panel.read("complete", 66000).shown, "本次回收已完成。");
  }
  const data = { ...step("restoring").resources, memory_reclaim_blocker: "memory-reclaim-invalid" };
  const view = reclaimView({ data, running: true, busy: false, fresh: true }, tr);
  assert.equal(view.alert, invalidReservationMessage);
  assert.equal(view.feedback, "已达到回收目标，正在恢复环境内存上限…");
  assert.equal(view.canRelease, false);
});

test("every server blocker wins over stale timeout advice, without settling someone else's request", () => {
  for (const [blocker, message] of [["memory-reclaim-pending", "已有内存回收请求等待处理。"],
    ["memory-reclaim-busy", "另一个操作仍在进行，请稍候"], ["memory-reclaim-invalid", invalidReservationMessage]]) {
    const pending = { id: "missing", previous: "0000000000000001", sentAt: 0, deadline: 35000 };
    const data = { ...step("idle").resources, memory_reclaim_blocker: blocker, readStartedAt: 36000 };
    const view = reclaimView({ data, running: true, busy: false, fresh: true, pending }, tr);
    assert.equal(view.canRelease, false);
    assert.equal(view.alert || view.feedback, message);
    assert.equal(view.settled, false);
  }
});

test("only the running agent's sample can enable a release, as the handler decides", () => {
  const panel = reclaimWindow();
  const previous = step("previous_agent_sample");
  assert.equal(previous.resources.memory_reclaim_sample_current, false);
  assert.equal(previous.release.status, 409);
  assert.deepEqual(panel.read("previous_agent_sample", 0), { canRelease: false, shown: "等待采样", error: "" });
  const current = step("current_agent_sample");
  assert.equal(current.release.status, 200);
  assert.equal(panel.read("current_agent_sample", 4000).canRelease, true);
  panel.release(current.release, 4000);
  assert.equal(panel.read("current_agent_sample", 5000).shown, "已请求回收，等待采样。");

  // The handler accepts a sample under ten seconds old; so does the panel.
  for (const name of ["idle", "complete", "newer_request_complete"]) {
    assert.equal(observationIsFresh({ ...step(name).resources, readStartedAt: 0 }, 9999), true, name);
    assert.equal(observationIsFresh({ ...step(name).resources, readStartedAt: 0 }, 10000), false, name);
  }
});
