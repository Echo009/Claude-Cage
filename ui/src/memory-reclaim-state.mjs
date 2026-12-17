export function observationIsFresh(data, now = performance.now(), wall = Date.now()) {
  if (!data?.observation) return false;
  // Count time in flight too: a delayed response must not renew an old sample.
  const age = Number.isFinite(data.observation_age_ms)
    ? data.observation_age_ms + (now - data.readStartedAt)
    : wall - Date.parse(data.observation.observed_at);
  return age >= -5000 && age < 10000;
}

// A pass that lowered the target stays restore_pending until a sample shows
// the full budget again, also after it was interrupted or the mode changed.
// Until then a release is refused, so that state is always explained.
export function showsReclaimFeedback(mode, sample) {
  if (!sample) return false;
  if (sample.active || sample.restore_pending) return true;
  return mode === "manual" ? sample.trigger === "manual" : mode === "smart" && sample.trigger === "host_warning";
}

export function reclaimFeedback(sample, tr) {
  if (sample.result === "restore_timeout") return tr("恢复环境内存上限超时。");
  if (sample.result === "restoring") return tr("已达到回收目标，正在恢复环境内存上限…");
  if (sample.active) return tr("正在回收内存…");
  if (sample.restore_pending) return tr("本次回收已停止，正在恢复环境内存上限…");
  switch (sample.result) {
    case undefined: return "";
    case "complete": return tr("本次回收已完成。");
    case "nothing_to_release": return tr("暂无可回收的内存。");
    case "host_pressure_ended":
    case "guest_pressure":
    case "guest_use_grew":
    case "below_guest_need":
    case "guest_restarted":
    case "mode_changed": return tr("本次回收已停止。");
    default: return tr("回收未完成，请稍后重试。");
  }
}

// The reclaim state a refused release was judged against. Another agent,
// mode, request or phase makes that refusal outdated.
export function reclaimStateKey(observation) {
  const sample = observation?.memory_reclaim;
  return JSON.stringify([observation?.pid, sample?.mode, sample?.request, sample?.active, sample?.restore_pending, sample?.result]);
}

// Owned by one window's connection and account. Closing a settings page
// keeps this state, replacing the owner drops it, including late replies.
export const emptyReclaimMemory = Object.freeze({ pending: null, conflict: null, unverified: null, error: "", sending: null });

export function reclaimReducer(state, event) {
  switch (event.type) {
    case "submit":
      return { ...(event.body.release ? emptyReclaimMemory : state), error: "", conflict: null, sending: event.body };
    case "reply": {
      const { body, reply, error, sentAt, now, observation } = event;
      if (state.sending !== body) return state;
      if (body.release && (!error || releaseOutcomeUnknown(error))) {
        // An ambiguous reply must not cause a second POST.
        return { ...emptyReclaimMemory, pending: pendingRelease(reply, body.request_id, sentAt, now) };
      }
      const conflict = body.release && error?.status === 409 ? refusedRelease(error.recovery, observation, now) : null;
      return { ...state, sending: null, error: error?.message ?? "", conflict };
    }
    case "poll": {
      // A render based on an older snapshot must not settle a later click.
      if (state !== event.source) return state;
      const { settled, seen, unverified, conflictResolved } = event;
      if (!settled && !seen && unverified === state.unverified && !conflictResolved) return state;
      let pending = state.pending;
      if (settled) pending = null;
      else if (seen && pending) pending = { ...pending, seen: true };
      const error = conflictResolved ? "" : state.error;
      const conflict = conflictResolved ? null : state.conflict;
      if (!pending && !unverified && !conflict && !error && !state.sending) return emptyReclaimMemory;
      return { ...state, pending, unverified, conflict, error };
    }
    default:
      throw new Error("Unknown reclaim event");
  }
}

// Use the same 8 random bytes as a server-assigned release ID. The window
// needs its ID before sending, since a lost response can still mean success.
export function newReleaseID() {
  return Array.from(crypto.getRandomValues(new Uint8Array(8)), byte => byte.toString(16).padStart(2, "0")).join("");
}

export function pendingRelease(reply, requestID, sentAt, now) {
  return {
    id: reply?.request ?? requestID,
    previous: reply?.previous,
    sentAt,
    deadline: now + 35000,
  };
}

// Only the handler's own refusal (4xx) settles a release. Without a reply, or
// with a 5xx from it or a gateway in front of it, the request may still have
// been accepted: wait for its ID like a lost reply instead of offering a retry.
export function releaseOutcomeUnknown(error) {
  return !error?.status || error.status >= 500;
}

// Match the refusal against a subsequent resource read, never translated
// text. A lock or reservation can disappear without a new guest sample.
export function refusedRelease(recovery, observation, now) {
  return { recovery, at: now, key: reclaimStateKey(observation), sample: observation?.observed_at };
}

// The handler's text for a reservation that is not a request file.
export const invalidReservationMessage = "内存回收请求记录异常，暂时无法释放内存。异常解除后会自动恢复；若持续出现，请在设置中导出诊断包。";

function refusalEnded(conflict, data, busy) {
  if (!(data.readStartedAt > conflict.at)) return false;
  const { observation, memory_reclaim_blocker: blocker } = data;
  if (conflict.recovery === "memory-reclaim-busy") {
    return !busy && blocker !== "memory-reclaim-busy";
  }
  // The mode was not manual or the VM not running when the click arrived.
  // Another window may have switched away and back before any new sample:
  // a later read in manual mode with a running agent (required by the
  // caller) answers it. A lock or queued request still blocks the button.
  if (conflict.recovery === "memory-reclaim-mode") return true;
  if (conflict.recovery === "memory-reclaim-invalid") {
    return blocker !== undefined && blocker !== "memory-reclaim-invalid";
  }
  if (conflict.recovery === "memory-reclaim-pending" && blocker !== undefined) {
    const sample = observation.memory_reclaim;
    return blocker !== "memory-reclaim-pending" || sample.active || sample.restore_pending;
  }
  return reclaimStateKey(observation) !== conflict.key ||
    (conflict.recovery === "memory-reclaim-sample" && observation.observed_at !== conflict.sample);
}

// Everything the panel derives from one read of the resources endpoint.
// pending tracks this window's release, conflict a refusal with 409, and
// unverified a later request that replaced this window's own result.
export function reclaimView({ data, running, busy, fresh, pending, conflict, unverified, error = "" }, tr) {
  const mode = data.memory_reclaim_mode;
  const manual = mode === "manual";
  const observation = data.observation;
  const sample = observation?.memory_reclaim;
  // Only a fresh sample from the agent of the running instance can speak
  // for its reclaim state.
  const current = Boolean(running && !data.memory_reclaim_restart_required && data.memory_reclaim_sample_current === true &&
    fresh && observation?.guest && sample?.mode === mode);
  // A failed target write can still report an ongoing recovery and timeout.
  const ready = current && !observation.error;
  const progressing = current && (sample.active || sample.restore_pending);
  const blocker = running && manual && data.memory_reclaim_blocker;
  // After POST the panel redraws with the cached read. Only a read started
  // after the click can answer or supersede this window's request.
  const after = !pending || data.readStartedAt > pending.sentAt;
  // A failed target write still names the pass it belongs to.
  const reported = current && after ? sample.request : undefined;
  const observed = Boolean(pending && reported !== undefined && reported === pending.id);
  // Once the agent showed this request in progress it is tracked to its own
  // result: its lifetime no longer applies, and any other request in a later
  // sample, even without a receipt, can only have replaced it.
  const seen = Boolean(pending && (pending.seen || (observed && progressing)));
  const finished = observed && !sample.active && !sample.restore_pending;
  // Before it was seen, only a receipt tells us which request preceded ours.
  // Without it a different ID might be older, so wait for an exact match or
  // the deadline.
  const superseded = Boolean(pending && current && after && !observed &&
    (seen || (pending.previous !== undefined && reported && reported !== pending.previous)));
  // Polling pauses when hidden. Only a fresh read started after the agent's
  // 30s request lifetime plus one poll can justify a retry.
  const expired = Boolean(pending && ready && !observed && !seen && !superseded && data.readStartedAt >= pending.deadline);
  const replaced = manual && reported && (superseded || reported === unverified) ? reported : null;
  const conflictResolved = Boolean(conflict && (!running || !manual ||
    ((ready || progressing) && refusalEnded(conflict, data, busy))));
  const canRelease = Boolean(manual && ready && sample.active === false && !sample.restore_pending && !busy && !blocker &&
    (!conflict || conflictResolved) &&
    (!pending || expired || superseded || finished));
  // Keep admission errors separate from progress. The current reservation
  // can explain a disabled button even if the earlier POST was inconclusive.
  const alert = blocker === "memory-reclaim-invalid" ? tr(invalidReservationMessage) : conflictResolved ? "" : error;
  let feedback = "";
  if (manual && !running) feedback = tr("环境未运行");
  else if (data.memory_reclaim_restart_required) feedback = tr("请重启环境以应用内存回收模式。");
  // Agent progress takes precedence over this window's unconfirmed click.
  // It does not acknowledge the click unless the IDs also match.
  else if (progressing) feedback = reclaimFeedback(sample, tr);
  else if (ready && blocker === "memory-reclaim-busy") feedback = tr("另一个操作仍在进行，请稍候");
  else if (ready && blocker === "memory-reclaim-pending" && (!pending || expired || finished || superseded)) feedback = tr("已有内存回收请求等待处理。");
  else if (expired) feedback = pending.previous === undefined ? tr("暂时无法确认") : tr("回收未完成，请稍后重试。");
  else if (pending && !seen && !observed && !superseded) feedback = tr("已请求回收，等待采样。");
  else if (running && !ready) feedback = tr("等待采样");
  else if (replaced) feedback = tr("已有较新的回收请求，无法核实此前请求的结果。");
  else if (ready && showsReclaimFeedback(mode, sample)) feedback = reclaimFeedback(sample, tr);
  return {
    mode, manual, ready, canRelease, alert, feedback: alert && !progressing ? "" : feedback,
    // The component clears its request once its own result is published or
    // it was replaced; progress alone does not answer it.
    settled: Boolean(pending && (finished || superseded || !running || !manual)),
    // The component marks its request once the agent showed it in progress.
    seen: Boolean(pending && !pending.seen && seen),
    // Kept while samples still show the replacing request; an unready read
    // neither confirms nor drops it.
    unverified: !manual || !running ? null : replaced ?? (ready ? null : unverified ?? null),
    conflictResolved,
  };
}
