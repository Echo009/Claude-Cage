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

// A release refused with 409, and what makes the refusal outdated. The
// handler names its reason in X-Cage-Recovery; the translated text is never
// compared. Waiting for a new sample ends with the next sample of the running
// agent, even one in the same state. A busy operation is transient, while
// another window's pending request needs a change in reclaim state.
export function refusedRelease(recovery, observation, now) {
  return {
    key: reclaimStateKey(observation),
    sample: recovery === "memory-reclaim-sample" ? observation?.observed_at ?? null : undefined,
    busyAt: recovery === "memory-reclaim-busy" ? now : undefined,
  };
}

// Everything the panel derives from one read of the resources endpoint.
// pending tracks this window's release, conflict a refusal with 409, and
// unverified a later request that replaced this window's own result.
export function reclaimView({ data, running, busy, fresh, pending, conflict, unverified }, tr) {
  const mode = data.memory_reclaim_mode;
  const manual = mode === "manual";
  const observation = data.observation;
  const sample = observation?.memory_reclaim;
  // Only a fresh sample from the agent of the running instance can speak
  // for its reclaim state.
  const ready = Boolean(running && !data.memory_reclaim_restart_required && data.memory_reclaim_sample_current === true &&
    fresh && observation?.guest && sample?.mode === mode);
  // After POST the panel redraws with the cached read. Only a read started
  // after the click can answer or supersede this window's request.
  const latest = ready && (!pending || data.readStartedAt > pending.sentAt) ? sample.request : undefined;
  const observed = Boolean(pending && latest && latest === pending.id);
  // Only a receipt tells us which request preceded ours. Without it a
  // different ID might be older, so wait for an exact match or the deadline.
  const superseded = Boolean(pending?.previous !== undefined && latest && !observed && latest !== pending.previous);
  // Polling pauses when hidden. Only a fresh read started after the agent's
  // 30s request lifetime plus one poll can justify a retry.
  const expired = Boolean(pending && ready && !observed && !superseded && data.readStartedAt >= pending.deadline);
  const replaced = manual && latest && (superseded || latest === unverified) ? latest : null;
  const canRelease = Boolean(manual && ready && sample.active === false && !sample.restore_pending && !busy &&
    (!pending || expired || superseded));
  const conflictResolved = Boolean(conflict && (!running || !manual || (ready && (
    reclaimStateKey(observation) !== conflict.key ||
    (conflict.sample !== undefined && observation.observed_at !== conflict.sample) ||
    (conflict.busyAt !== undefined && !busy && data.readStartedAt > conflict.busyAt)
  ))));
  let feedback = "";
  if (manual && !running) feedback = tr("环境未运行");
  else if (data.memory_reclaim_restart_required) feedback = tr("请重启环境以应用内存回收模式。");
  else if (expired) feedback = tr("回收未完成，请稍后重试。");
  else if (pending && !observed && !superseded) feedback = tr("已请求回收，等待采样。");
  else if (running && !ready) feedback = tr("等待采样");
  // The agent's actual progress comes first, whoever requested it.
  else if (ready && (sample.active || sample.restore_pending)) feedback = reclaimFeedback(sample, tr);
  else if (replaced) feedback = tr("已有较新的回收请求，无法核实此前请求的结果。");
  else if (ready && showsReclaimFeedback(mode, sample)) feedback = reclaimFeedback(sample, tr);
  return {
    mode, manual, ready, canRelease, feedback,
    // The component clears its request once it is answered or replaced.
    settled: Boolean(pending && (observed || superseded || !running || !manual)),
    // Kept while samples still show the replacing request; an unready read
    // neither confirms nor drops it.
    unverified: !manual || !running ? null : replaced ?? (ready ? null : unverified ?? null),
    conflictResolved,
  };
}
