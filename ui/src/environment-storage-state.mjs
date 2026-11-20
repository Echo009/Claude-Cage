export function storageCanChange(location) {
  return Boolean(location?.directory && location.can_change !== false);
}

export function storageApplyState({ location, directory = "", busy = false, recoveryRequired = false }) {
  const trimmed = directory.trim();
  const missing = Boolean(location?.missing);
  const canEdit = !busy && !recoveryRequired && storageCanChange(location);
  const sameDirectory = Boolean(trimmed) && trimmed === location?.directory;
  const recreating = Boolean(missing && sameDirectory);
  const canApply = Boolean(canEdit && trimmed && (missing || !sameDirectory));
  const canResetDefault = Boolean(canEdit && missing && location?.default_directory);
  const applyLabel = location?.has_environment
    ? "迁移到此位置"
    : recreating
      ? "重新创建并使用此位置"
      : "使用此位置";
  return {
    canEdit,
    missing,
    sameDirectory,
    recreating,
    canApply,
    canResetDefault,
    applyLabel,
  };
}

export function storageChangePayload(location, directory, { resetDefault = false } = {}) {
  if (resetDefault) {
    return {
      directory: location.default_directory,
      previous: location.directory,
      migrate: false,
      reset_default: true,
    };
  }
  return {
    directory: directory.trim(),
    previous: location.directory,
    migrate: Boolean(location.has_environment),
  };
}

export function storageChangeSettled(pending, job, nextLocation) {
  if (job?.id === pending.id && job.error) {
    return { ok: false, error: job.error };
  }
  if (job?.id === pending.id || (nextLocation?.directory && nextLocation.directory === pending.path && !nextLocation.missing)) {
    return { ok: true, error: "" };
  }
  return { ok: false, error: "操作已结束，请核对当前环境目录后重试。" };
}

export function initialStorageValue(location) {
  return {
    location,
    directory: location?.missing
      ? (location.default_directory || "")
      : (location?.suggested_directory || location?.directory || ""),
  };
}

export function missingStorageNotice(location) {
  if (!location?.missing) return "";
  return `当前配置的环境存储目录不存在（${location.directory}），可能已被删除或原磁盘未连接。请重新连接原磁盘后点击「重新读取」，或选择新的空文件夹、重新创建该目录，或点击「恢复默认」。`;
}

export function missingStorageConfirm(location, targetPath, { resetDefault = false } = {}) {
  if (resetDefault) {
    return {
      title: "恢复默认环境存储目录？",
      body: `当前记录的目录 ${location.directory} 不存在。继续后会恢复使用默认目录 ${location.default_directory}；如果原目录位于未连接的磁盘上，原磁盘数据不会被删除。`,
      confirm: "恢复默认",
    };
  }
  const recreating = targetPath === location.directory;
  return {
    title: recreating ? "重新创建环境存储目录？" : "更换环境存储目录？",
    body: `当前记录的目录 ${location.directory} 不存在。继续后会改用 ${targetPath} 作为环境存储目录；如果原目录位于未连接的磁盘上，原磁盘数据不会被删除。`,
    confirm: recreating ? "重新创建" : "使用此位置",
  };
}

export function initializationStorageState({ value, disabled = false }) {
  const location = value?.location;
  const missing = Boolean(location?.missing);
  const locked = Boolean(disabled || !value || location?.has_environment || location?.can_change === false);
  const trimmed = (value?.directory || "").trim();
  const sameAsMissing = Boolean(missing && trimmed && trimmed === location?.directory);
  const canUseDefault = Boolean(!locked && missing && location?.default_directory && trimmed !== location.default_directory);
  const canRecreateMissing = Boolean(!locked && sameAsMissing);
  return {
    missing,
    locked,
    sameAsMissing,
    canUseDefault,
    canRecreateMissing,
  };
}
