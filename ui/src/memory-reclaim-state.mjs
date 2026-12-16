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
