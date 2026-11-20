import React, { useEffect, useState } from "react";
import { FolderOpen } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import { SafetyMessage } from "./safety-message";
import { translate, useTranslation } from "./interface-language.mjs";
import {
  missingStorageConfirm,
  missingStorageNotice,
  storageApplyState,
  storageChangePayload,
  storageChangeSettled,
} from "./environment-storage-state.mjs";

export function EnvironmentStorage({ status, onConfirm }) {
  const tr = useTranslation();
  const [location, setLocation] = useState(null);
  const [pending, setPending] = useState(null);
  const [directory, setDirectory] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [attempt, retry] = useState(0);
  const job = status.job;
  const recovery = status.storage_recovery?.required ? status.storage_recovery : location?.recovery;
  const storageJob = job?.kind === "storage" || job?.kind === "storage-recovery";
  const busy = submitting || Boolean(pending) || Boolean(job?.running);
  const state = storageApplyState({ location, directory, busy, recoveryRequired: Boolean(recovery?.required) });
  useEffect(() => {
    let live = true;
    if (pending && job?.id === pending.previousJob) return;
    if (storageJob && job.running) return;
    api("/environment/storage").then((next) => {
      if (!live) return;
      setLocation(next);
      if (pending) {
        setPending(null);
        const settled = storageChangeSettled(pending, job, next);
        if (settled.ok) { setDirectory(""); setError(""); }
        else setError(settled.error);
      } else {
        setError("");
      }
    }).catch((e) => {
      if (live) { setError(e.message); setPending(null); }
    });
    return () => { live = false; };
  }, [pending, job?.id, job?.running, storageJob, status.storage_recovery?.required, attempt]);

  const choose = async () => {
    setError("");
    try {
      const selected = await native("chooseFolder", { purpose: "environmentStorage" });
      if (selected) setDirectory(selected);
    } catch { setError("未能选择文件夹，请直接填写绝对路径。"); }
  };
  const submitChange = async (payload, targetPath) => {
    setSubmitting(true);
    setError("");
    try {
      const accepted = await api("/environment/storage", payload);
      setPending({ id: accepted.id, previousJob: job?.id, path: targetPath });
    } catch (e) { setError(e.message); }
    finally { setSubmitting(false); }
  };
  const apply = async () => {
    if (!state.canApply) return;
    const path = directory.trim();
    if (location.has_environment && onConfirm && !(await onConfirm({
      title: "迁移本机环境？",
      body: translate("请先保存文件。Cage 会停止环境和终端，将虚拟磁盘复制到 {0}，校验后再切换位置。原数据保留为备份，迁移完成后可手动启动环境。", path),
      confirm: "迁移环境",
    }))) return;
    if (location.missing && onConfirm && !(await onConfirm(missingStorageConfirm(location, path)))) return;
    await submitChange(storageChangePayload(location, path), path);
  };
  const resetDefault = async () => {
    if (!state.canResetDefault) return;
    if (onConfirm && !(await onConfirm(missingStorageConfirm(location, location.default_directory, { resetDefault: true })))) return;
    await submitChange(storageChangePayload(location, "", { resetDefault: true }), location.default_directory);
  };
  const recover = async (repair) => {
    if (busy) return;
    setSubmitting(true);
    setError("");
    try {
      const accepted = await api("/environment/storage/recover", { repair });
      setPending({ id: accepted.id, previousJob: job?.id });
    } catch (e) { setError(e.message); }
    finally { setSubmitting(false); }
  };
  return <section className="environment-versions environment-storage" aria-label={tr("本机环境存储")}>
    <h4>{tr("本机环境存储")}</h4>
    {recovery?.required ? <>
      <p className="field-help">{tr("环境存储需要恢复。请连接迁移使用的磁盘后重试。恢复完成后可以启动环境。")}</p>
      <p role="alert" className="error-message"><SafetyMessage message={recovery.error} /></p>
      <div className="storage-actions">
        <button type="button" disabled={busy} onClick={() => recover(false)}>{tr("重试恢复")}</button>
        {recovery.repair_allowed && <button type="button" disabled={busy} onClick={() => recover(true)}>{tr("修复系统助手并恢复")}</button>}
      </div>
      {recovery.repair_allowed && <p className="field-help storage-repair-help">{tr("修复系统助手需要 Windows 系统授权。完成后会继续恢复原环境。")}</p>}
    </> : <>
    <p className="field-help">{tr("系统镜像、下载缓存和虚拟磁盘可以放在另一块本地磁盘。项目文件保存在各自的项目文件夹。")}</p>
    <div className="setting-summary-row"><span>{tr("当前环境目录")}</span><strong>{location?.directory || tr("正在读取…")}</strong></div>
    {state.missing && <p role="alert" className="error-message"><SafetyMessage message={missingStorageNotice(location)} /></p>}
    {status.environment_identity_directory && status.environment_identity_directory !== status.environment_directory &&
      <p className="field-help">{tr("原工作目录中的文件保留在") + " "}<code>{status.environment_identity_directory}</code>{tr("。需要使用时可从工作台添加该文件夹；位于 Cage 私有配置目录中的项目需先移到配置目录之外。")}</p>}
    {location?.backup && <p className="field-help">{tr("迁移前的备份保存在") + " "}<code>{location.backup}</code>{tr("。确认新环境能正常启动、文件和登录状态齐全后，可自行清理备份。")}</p>}
    <label>{tr("新存储位置")}
      <input value={directory} onChange={(e) => { setDirectory(e.target.value); setError(""); }} spellCheck="false"
        disabled={!state.canEdit} placeholder={tr("本地磁盘上专用空文件夹的完整路径")} />
    </label>
    <div className="storage-actions">
      {nativeAvailable() && <button type="button" disabled={!state.canEdit} onClick={choose}><FolderOpen size={15} />{tr("选择文件夹")}</button>}
      <button type="button" disabled={!state.canApply} onClick={apply}>
        {tr(state.applyLabel)}
      </button>
      {state.canResetDefault && <button type="button" disabled={busy} onClick={resetDefault}>{tr("恢复默认")}</button>}
      {state.missing && <button type="button" disabled={busy} onClick={() => { setError(""); retry(v => v + 1); }}>{tr("重新读取")}</button>}
    </div>
    </>}
    {storageJob && job.running && <p role="status" className="field-help">{job.message}</p>}
    {error && error !== recovery?.error && <p role="alert" className="error-message"><SafetyMessage message={error} /></p>}
  </section>;
}
