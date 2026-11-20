import React, { useEffect, useState } from "react";
import { FolderOpen } from "lucide-react";
import { api, native, nativeAvailable } from "./api";
import { useTranslation } from "./interface-language.mjs";
import {
  initialStorageValue,
  initializationStorageState,
  missingStorageNotice,
} from "./environment-storage-state.mjs";

export function InitializationStorage({ value, onChange, disabled }) {
  const tr = useTranslation();
  const [error, setError] = useState("");
  const [attempt, retry] = useState(0);
  const [recreating, setRecreating] = useState(false);
  useEffect(() => {
    if (value) return;
    let live = true;
    api("/environment/storage").then(location => {
      if (live) onChange(initialStorageValue(location));
    }).catch(error => { if (live) setError(error.message); });
    return () => { live = false; };
  }, [Boolean(value), onChange, attempt]);
  const state = initializationStorageState({ value, disabled: disabled || recreating });
  async function reload() {
    setError("");
    try {
      const location = await api("/environment/storage");
      onChange(initialStorageValue(location));
    } catch (error) { setError(error.message); }
  }
  async function choose() {
    try {
      const directory = await native("chooseFolder", { purpose: "environmentStorage" });
      if (directory) { onChange({ ...value, directory }); setError(""); }
    } catch (error) { setError(error.message); }
  }
  async function recreateMissing() {
    if (!state.canRecreateMissing) return;
    setRecreating(true);
    setError("");
    try {
      const target = value.location.directory;
      const accepted = await api("/environment/storage", { directory: target, previous: target, migrate: false });
      let job;
      do {
        await new Promise(resolve => setTimeout(resolve, 300));
        const next = await api("/status");
        job = next.job;
        if (job?.id !== accepted.id) throw new Error("存储操作状态已变化，请核对目录后重试。");
      } while (job.running);
      if (job.error) throw new Error(job.error);
      const location = await api("/environment/storage");
      onChange(initialStorageValue(location));
    } catch (error) { setError(error.message); }
    finally { setRecreating(false); }
  }
  return <section className="initialization-storage" aria-label={tr("环境存储目录")}>
    <label htmlFor="initialization-directory">{tr("存储目录")}</label>
    <p>{tr("系统镜像、下载缓存和虚拟磁盘保存在这里。已填入默认目录，不需要更换磁盘时可直接保留；也可以选择其他本地磁盘上的专用空文件夹。")}</p>
    <p>{tr("这是 Cage 的环境数据目录。更新、重装或卸载应用会保留这里的数据；请勿手动删除。")}</p>
    {state.missing && <p role="alert">{missingStorageNotice(value.location)}</p>}
    <div className="initialization-directory-control">
      <input id="initialization-directory" value={value?.directory || ""} disabled={state.locked} spellCheck={false} placeholder={value ? tr("请输入存储目录的完整路径") : tr("正在读取默认目录…")} onChange={event => onChange({ ...value, directory: event.target.value })} />
      {nativeAvailable() && <button type="button" disabled={state.locked} onClick={choose}><FolderOpen size={16} />{tr("选择文件夹")}</button>}
    </div>
    {state.missing && <div className="storage-actions">
      {state.canRecreateMissing && <button type="button" disabled={state.locked} onClick={recreateMissing}>{tr("使用此位置")}</button>}
      {state.canUseDefault && <button type="button" disabled={state.locked} onClick={() => { onChange({ ...value, directory: value.location.default_directory }); setError(""); }}>{tr("恢复默认")}</button>}
      <button type="button" disabled={disabled || recreating} onClick={reload}>{tr("重新读取")}</button>
    </div>}
    {value?.location.has_environment && <p>{tr("已有虚拟磁盘，继续使用原存储目录。完成初始化后可在设置中迁移。")}</p>}
    {error && <p role="alert">{tr(error)}<button type="button" onClick={() => { setError(""); if (value) reload(); else retry(v => v + 1); }}>{tr("重新读取")}</button></p>}
  </section>;
}
