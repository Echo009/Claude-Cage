import React, { useEffect, useState } from "react";
import { api } from "./api";
import { Modal } from "./modal";
import { accountCaption, useAccountPrivacy } from "./account-privacy";
import { useTranslation } from "./interface-language.mjs";
import { PluginNetworkSetup } from "./plugin-network-setup";

export function MigrationChoice({
  host,
  accounts,
  busy,
  error,
  onCancel,
  onPrepare,
}) {
  const tr = useTranslation();
  const hidden = useAccountPrivacy();
  const [id, setID] = useState(accounts.length === 1 ? accounts[0].id : "");
  const account = accounts.find((a) => a.id === id);
  return (
    <Modal
      title={tr("选择要迁移的本机账号")}
      onClose={busy ? undefined : onCancel}
      footer={
        <>
          <button disabled={busy} onClick={onCancel}>
            {tr("取消")}
          </button>
          <button
            className="primary"
            disabled={busy || !account}
            onClick={() =>
              onPrepare({
                id,
                email: account.email || "",
                number: account.number || 0,
              })
            }
          >
            {tr("准备并切换到远端")}
          </button>
        </>
      }
    >
      <div className="ssh-dialog-body">
        <p>
          <strong>{host.name}</strong> ·{" "}
          <bdi>
            {host.user}@{host.host}:{host.port}
          </bdi>
        </p>
        {accounts.map((a) => (
          <label className="migration-choice" key={a.id}>
            <input
              type="radio"
              name="source-account"
              checked={a.id === id}
              disabled={busy}
              onChange={() => setID(a.id)}
            />
            <span>
              {accountCaption(a, hidden, tr)}
              {!hidden && a.email && a.label && a.label !== a.email && (
                <small>{a.email}</small>
              )}
            </span>
          </label>
        ))}
        {!accounts.length ? (
          <p>{tr("无可用账号")}</p>
        ) : (
          <p>
            {tr(
              "请先保存工作。浏览器和 Desktop 会短暂关闭后重新打开。本机容器保持运行，确认后才发送。",
            )}
          </p>
        )}
        {busy && <p role="status">{tr("正在准备…")}</p>}
        {error && (
          <p className="error-message" role="alert">
            {tr(error)}
          </p>
        )}
      </div>
    </Modal>
  );
}

const outcomes = {
  empty: "未包含",
  missing: "未包含",
  restored: "已导入",
  kept: "已保留",
  queued: "等待首次启动",
  pending: "等待重试",
  failed: "操作失败",
  unsupported: "暂时无法确认",
};

export function SSHMigration({ host, onConfirm, onClose }) {
  const tr = useTranslation();
  const hidden = useAccountPrivacy();
  const [summary, setSummary] = useState(null);
  const [step, setStep] = useState("review");
  const [result, setResult] = useState(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    api("/client/migration")
      .then(setSummary)
      .catch((e) => setError(e.message));
  }, []);
  const finish = async (cancel) => {
    setBusy(true);
    setError("");
    try {
      if (cancel) {
        await api("/client/migration", undefined, "DELETE");
        onClose();
        return;
      }
      const value = await api("/client/migration", {});
      if (value.error) throw new Error(value.error);
      setResult(value);
      setStep(value.partial ? "partial" : "done");
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy(false);
    }
  };
  if (step === "network")
    return (
      <PluginNetworkSetup
        exitNodeID=""
        onConfirm={onConfirm}
        onFinish={({ configured }) =>
          setStep(configured ? "confirm" : "review")
        }
      />
    );
  const complete = step === "done";
  return (
    <section className="ssh-migration">
      <h2>
        {tr(
          complete
            ? "已导入"
            : step === "partial"
              ? "部分数据尚未恢复"
              : step === "confirm"
                ? "确认发送到远端"
                : "从本机导入",
        )}
      </h2>
      {summary && (
        <>
          <p>
            <strong>{accountCaption(summary, hidden, tr)}</strong> →{" "}
            <bdi>{host}</bdi>
          </p>
          <dl>
            {[
              ["browser", "浏览器", "cookies"],
              ["code", "Claude Code", "code"],
              ["desktop", "Claude Desktop", "desktop"],
            ]
              .filter(([key]) => summary[key])
              .map(([key, title, field]) => (
                <div key={key}>
                  <dt>{tr(title)}</dt>
                  <dd>
                    {tr(
                      result ? outcomes[result[field]] || "暂时无法确认" : "账号授权",
                    )}
                  </dd>
                </div>
              ))}
          </dl>
          <p>
            {tr(
              complete
                ? "请在远端核对登录状态，可能需要重新登录。"
                : result
                  ? "可重试，已恢复的数据会保留。"
                  : "仅添加账号，保留远端设备和网络。不传代理、项目或磁盘。15 分钟后或断开 SSH 时失效。",
            )}
          </p>
          {step === "confirm" && (
            <p>
              {tr(
                "请只向可信服务器发送登录数据。取消不会撤销网络更改。",
              )}
            </p>
          )}
        </>
      )}
      {error && (
        <p className="error-message" role="alert">
          {tr(error)}
        </p>
      )}
      {busy && <p role="status">{tr("正在导入…")}</p>}
      <footer>
        {complete || (!summary && error) ? (
          <button onClick={onClose}>{tr("返回工作台")}</button>
        ) : (
          summary && (
            <>
              <button disabled={busy} onClick={() => finish(true)}>
                {tr(result ? "返回工作台" : "取消")}
              </button>
              {step !== "review" && (
                <button
                  disabled={busy}
                  onClick={() => {
                    setStep("network");
                    setError("");
                  }}
                >
                  {tr("配置网络与代理")}
                </button>
              )}
              <button
                className="primary"
                disabled={busy}
                onClick={() =>
                  step === "review" ? setStep("network") : finish(false)
                }
              >
                {tr(
                  step === "review"
                    ? "网络检查"
                    : result
                      ? "重试"
                      : "发送并导入",
                )}
              </button>
            </>
          )
        )}
      </footer>
    </section>
  );
}
