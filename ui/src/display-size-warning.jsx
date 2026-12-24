import React, { useState } from "react";
import { X } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";

// Remain dismissed across automatic retries. The next failure after a
// successful resize mounts a new warning.
export function DisplaySizeWarning({ className, onRetry }) {
  const tr = useTranslation();
  const [dismissed, setDismissed] = useState(false);
  if (dismissed) return null;
  return (
    <div className={className} role="alert">
      {tr("画面尺寸未能同步，显示比例可能不准确。")}{" "}
      <button type="button" className="text-button" onClick={onRetry}>{tr("重试调整")}</button>
      <button type="button" className="icon-button" aria-label={tr("关闭")} title={tr("关闭")} onClick={() => setDismissed(true)}>
        <X size={15} aria-hidden="true" />
      </button>
    </div>
  );
}
