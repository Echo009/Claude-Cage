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

// Everything the panel derives from one read of the resources endpoint.
// pending is the release this window submitted ({id, previous, deadline}),
// conflict the reclaim state a release was refused against with 409, and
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
  const latest = ready ? sample.request : undefined;
  const observed = Boolean(pending && latest && (pending.id ? latest === pending.id : latest !== pending.previous));
  // The agent keeps only the latest result. A request published after this
  // window's own means that result can no longer be read: unverifiable, not
  // a failure.
  const superseded = Boolean(pending?.id && latest && latest !== pending.id && latest !== pending.previous);
  // Polling pauses when hidden. Only a fresh read started after the agent's
  // 30s request lifetime plus one poll can justify a retry.
  const expired = Boolean(pending && ready && !observed && !superseded && data.readStartedAt >= pending.deadline);
  const replaced = manual && latest && (superseded || latest === unverified) ? latest : null;
  const canRelease = Boolean(manual && ready && sample.active === false && !sample.restore_pending && !busy &&
    (!pending || expired || superseded));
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
    // A refusal is outdated once the agent reports a different state.
    conflictResolved: Boolean(conflict &&(!running || !manual || (ready && reclaimStateKey(observation) !== conflict))),
  };
}
