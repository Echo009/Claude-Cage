import React, { useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { TerminalSquare } from "lucide-react";
import { AgentIcon } from "./agent-icon";
import { InlineSelect } from "./inline-select";
import { useTranslation } from "./interface-language.mjs";
import { TERMINAL_LIMIT } from "./session-order.mjs";

export function TerminalMenu({ choice, busy, atLimit = false, profiles, usesOfficialCLI, onClose, onSelect }) {
  const tr = useTranslation();
  const menu = useRef(null);
  const [configuring, setConfiguring] = useState(false);
  const [account, setAccount] = useState("auto");
  const [handoff, setHandoff] = useState(false);
  const popupRoot = choice.anchor?.closest(".workbench-shell") || document.body;
  const close = useRef(onClose);
  close.current = onClose;
  useLayoutEffect(() => {
    const node = menu.current;
    const anchor = choice.anchor;
    if (!anchor?.isConnected) {
      close.current();
      return;
    }
    anchor.setAttribute("aria-expanded", "true");
    anchor.setAttribute("aria-controls", "terminal-create-menu");
    const dismiss = (restoreFocus = false) => {
      if (restoreFocus) anchor.focus();
      close.current();
    };
    const place = () => {
      if (!anchor.getClientRects().length) { dismiss(); return; }
      const { right, top, bottom } = anchor.getBoundingClientRect();
      const margin = 8, gap = 4;
      const above = top - gap - margin;
      const below = window.innerHeight - bottom - gap - margin;
      const contentHeight = node.scrollHeight + node.offsetHeight - node.clientHeight;
      const opensAbove = below < contentHeight && above > below;
      const height = Math.max(0, opensAbove ? above : below);
      node.style.maxHeight = `${height}px`;
      node.style.top = `${opensAbove ? top - gap - Math.min(contentHeight, height) : bottom + gap}px`;
      node.style.left = `${Math.max(margin, Math.min(right - node.offsetWidth, window.innerWidth - node.offsetWidth - margin))}px`;
    };
    place();
    node.querySelector("button:not(:disabled)")?.focus({ preventScroll: true });
    const resize = new ResizeObserver(place);
    resize.observe(anchor);
    resize.observe(node);
    const intersection = new IntersectionObserver(([entry]) => {
      if (!entry.isIntersecting) dismiss();
    });
    intersection.observe(anchor);
    const scroll = event => { if (!node.contains(event.target)) place(); };
    const outside = (event) => {
      if (!node.contains(event.target) && !anchor.contains(event.target)) dismiss();
    };
    const keydown = (event) => {
      if (event.defaultPrevented) return;
      if (event.key === "Escape" || !configuring && event.key === "Tab") {
        if (event.key === "Escape") event.preventDefault();
        event.stopPropagation();
        dismiss(true);
      } else if (!configuring && ["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) {
        event.preventDefault();
        const items = [...node.querySelectorAll("button:not(:disabled)")];
        const index = items.indexOf(document.activeElement);
        const next = event.key === "Home" ? 0 : event.key === "End" ? items.length - 1
          : (index + (event.key === "ArrowDown" ? 1 : -1) + items.length) % items.length;
        items[next]?.focus();
      }
    };
    const closeCommand = () => dismiss(true);
    document.addEventListener("click", outside, true);
    document.addEventListener("keydown", keydown);
    document.addEventListener("cage-close-modal", closeCommand);
    document.addEventListener("scroll", scroll, true);
    window.addEventListener("resize", place);
    return () => {
      anchor.setAttribute("aria-expanded", "false");
      anchor.removeAttribute("aria-controls");
      document.removeEventListener("click", outside, true);
      document.removeEventListener("keydown", keydown);
      document.removeEventListener("cage-close-modal", closeCommand);
      document.removeEventListener("scroll", scroll, true);
      window.removeEventListener("resize", place);
      resize.disconnect();
      intersection.disconnect();
    };
  }, [choice, configuring]);

  const selectAccount = (id) => {
    setAccount(id);
    setHandoff(id === "auto" && profiles.scheduling.switch_policy === "allow");
  };
  const configureCode = () => {
    if (!usesOfficialCLI) { onSelect("claude"); return; }
    const known = profiles.accounts || [];
    const initial = known.some(a => a.enabled && a.status === "ready") ? "auto"
      : known.find(a => a.status === "ready")?.id || (profiles.accounts ? "login" : "auto");
    selectAccount(initial);
    setConfiguring(true);
    void profiles.load();
  };
  if (configuring) {
    const accounts = profiles.accounts || [];
    const eligible = accounts.filter(a => a.enabled && a.status === "ready");
    const sources = account === "auto" ? eligible : accounts.filter(a => a.id === account);
    const hasBackup = sources.some(a => a.handoff_group && eligible.some(other =>
      other.id !== a.id && other.handoff_group === a.handoff_group));
    const handoffNote = account === "login" ? "登录后按该账号的接续分组查找备用账号。"
      : hasBackup ? "使用同一接续分组内的可用账号。"
      : "目前没有同组备用账号。在账号管理中设置接续分组并启用备用账号后生效。";
    return createPortal(<div ref={menu} id="terminal-create-menu" className="terminal-create-menu terminal-create-form"
      role="group" aria-label={tr("新建 Claude Code 终端")}>
      <label>{tr("启动账号")}
        <InlineSelect inline aria-label={tr("启动账号")} value={account} disabled={busy} onValueChange={selectAccount}>
          <option value="auto">{tr("自动选择账号")}</option>
          {(profiles.accounts || []).map(a => <option key={a.id} value={a.id}>
            {`#${String(a.number).padStart(2, "0")} ${a.label}${a.status === "ready" ? "" : " · " + tr("需要登录")}`}
          </option>)}
          <option value="login">{tr("在此终端登录")}</option>
        </InlineSelect>
      </label>
      <label className="check-line"><input type="checkbox" checked={handoff} disabled={busy}
        onChange={e => setHandoff(e.target.checked)} />{tr("额度用尽后自动接续")}</label>
      {handoff && <small>{handoffNote}</small>}
      <button className="primary" disabled={busy} onClick={() => onSelect("claude", account, handoff)}>{tr("创建 Claude Code 终端")}</button>
    </div>, popupRoot);
  }
  return createPortal(
    <div ref={menu} id="terminal-create-menu" className="menu terminal-create-menu" role="menu" aria-label={tr("新建终端")}
      aria-describedby={atLimit ? "terminal-limit-note" : undefined}>
      {atLimit && <p id="terminal-limit-note" className="terminal-limit-note">
        {tr("最多同时运行 {0} 个终端，请先关闭或归档不用的会话", TERMINAL_LIMIT)}
      </p>}
      <button role="menuitem" disabled={busy || atLimit} onClick={() => onSelect("shell")}>
        <TerminalSquare size={16} />{tr("普通终端")}
      </button>
      <button role="menuitem" disabled={busy || atLimit} onClick={configureCode}>
        <AgentIcon />{tr("Claude 终端")}
      </button>
    </div>,
    popupRoot,
  );
}
