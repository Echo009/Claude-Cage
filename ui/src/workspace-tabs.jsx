import { SidebarActionMenu } from "./sidebar-action-menu";
import { menuAnchor } from "./anchored-menu.mjs";
import { rememberDragRelease, reorderedTap } from "./reordered-tap.mjs";
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  FileCode2,
  Archive,
  LoaderCircle,
  Monitor,
  MoreHorizontal,
  Globe2,
  Pencil,
  Pin,
  PinOff,
  TerminalSquare,
  UsersRound,
  X,
} from "lucide-react";
import { dropAfter, tabName } from "./workspace-state.mjs";
import { AgentIcon } from "./agent-icon";
import { useTranslation } from "./interface-language.mjs";

export function TabIcon({ kind, favicon, agent, accountNumber, size = 16 }) {
  const [failed, setFailed] = useState("");
  if (kind === "terminal" && agent) return <AgentIcon accountNumber={accountNumber} size={Math.max(20, size)} />;
  if (kind === "terminal") return <TerminalSquare size={Math.max(20, size)} />;
  if (kind === "editor") return <FileCode2 size={size} />;
  if (typeof favicon === "string" && favicon.length <= 8192 &&
      /^data:image\/png;base64,[A-Za-z0-9+/=]+$/.test(favicon) && failed !== favicon)
    return <img src={favicon} className="tab-favicon" alt="" width={size} height={size}
      draggable={false} onError={() => setFailed(favicon)} />;
  return <Globe2 size={size} />;
}

function TerminalRowActions({ tab, title, pinned, busy, opening, onPin, onRename, onClose, onArchive, onSessionAccount }) {
  const tr = useTranslation();
  const [menu, setMenu] = useState(null);
  const id = React.useId();
  const label = tr("{0} 的操作", title);
  const PinIcon = pinned ? PinOff : Pin;
  const archive = tab.historySession || (tab.cli_session_id && !tab.closed && { id: tab.cli_session_id, title });
  const canSwitch = tab.historySession?.account_id && !tab.sessionRunningElsewhere && onSessionAccount;
  return (
    <div className="terminal-row-actions" role="group" aria-label={label}>
      <button className="icon-button" disabled={busy} aria-label={pinned ? tr("取消置顶") : tr("置顶")}
        onClick={() => onPin(tab.id)}>
        <PinIcon size={14} />
      </button>
      <button className="icon-button" disabled={busy} aria-label={label} aria-haspopup="menu"
        aria-expanded={Boolean(menu)} aria-controls={menu ? id : undefined}
        onClick={event => setMenu(menu ? null : menuAnchor(event))}>
        <MoreHorizontal size={15} />
      </button>
      {menu && <SidebarActionMenu id={id} menu={menu} label={label} onClose={() => setMenu(null)}>
        {canSwitch && <button role="menuitem" disabled={busy || opening} onClick={() => onSessionAccount(tab.historySession)}>
          <UsersRound size={15} />{tr("用其他账号继续")}
        </button>}
        <button role="menuitem" disabled={busy} onClick={() => onRename(tab)}>
          <Pencil size={15} />{tr("重命名")}
        </button>
        <div className="menu-separator" role="separator" />
        {archive && <button role="menuitem" disabled={busy} onClick={() => onArchive(archive, menu.anchor)}>
          <Archive size={15} />{tr("归档")}
        </button>}
        {!tab.historySession && <button role="menuitem" className="menu-item-danger" disabled={busy}
          onClick={() => onClose(tab, menu.anchor)}>
          <X size={15} />{tr("关闭终端")}
        </button>}
      </SidebarActionMenu>}
    </div>
  );
}

// Active content carries the strongest emphasis; titles and actions use the
// existing paper/selected/muted tokens, 14px type and 8px spacing in both layouts.
// Only already-open views belong here. Selecting a tab must preserve its
// page and unsaved edits, including when the project is no longer expanded.
export function PaneTabs({ tabs, active, label, title, onSelect }) {
  const strip = useRef(null);
  useLayoutEffect(() => {
    const list = strip.current;
    if (!list) return;
    const reveal = () => list.querySelector('[aria-selected="true"]')?.scrollIntoView({block:"nearest", inline:"nearest"});
    reveal();
    const observer = new ResizeObserver(reveal);
    observer.observe(list);
    // A vertical mouse wheel should reach offscreen tabs without selecting
    // one. Keep trackpad horizontal gestures and zoom with the browser.
    const wheel = event => {
      if (event.deltaX || !event.deltaY || event.ctrlKey || event.metaKey || event.shiftKey || list.scrollWidth <= list.clientWidth) return;
      const unit = event.deltaMode === 1 ? list.clientHeight : event.deltaMode === 2 ? list.clientWidth : 1;
      list.scrollLeft += (document.dir === "rtl" ? -1 : 1) * event.deltaY * unit;
      event.preventDefault();
    };
    list.addEventListener("wheel", wheel, { passive: false });
    return () => {
      list.removeEventListener("wheel", wheel);
      observer.disconnect();
    };
  }, [active, tabs.length]);
  if (tabs.length < 2) return null;
  const keydown = (event, index) => {
    const reverse = document.dir === "rtl";
    const step = event.key === "ArrowLeft" ? -1 : event.key === "ArrowRight" ? 1 : 0;
    if (!step && event.key !== "Home" && event.key !== "End") return;
    event.preventDefault();
    const next = event.key === "Home" ? 0 : event.key === "End" ? tabs.length - 1 :
      (index + (reverse ? -step : step) + tabs.length) % tabs.length;
    strip.current.children[next].focus();
    onSelect(tabs[next].id, false);
  };
  return <div className="pane-tabs" role="tablist" aria-label={label} ref={strip}>
    {tabs.map((tab,index) => {
      const name = title(tab);
      return <button key={tab.id} role="tab" type="button"
        aria-selected={active === tab.id} tabIndex={active === tab.id ? 0 : -1}
        title={[name, tab.workspace].filter(Boolean).join("\n")} onKeyDown={event => keydown(event,index)} onClick={() => onSelect(tab.id)}>
        {name}
      </button>;
    })}
  </div>;
}

export function WorkspaceTabs({
  tabs,
  saved,
  active,
  label,
  busy,
  ready,
  onSelect,
  onClose,
  onArchive,
  onRename,
  onPin,
  onSidebarReorder,
  splitDrag,
  openingSession,
  sessionOpenError,
  onSessionAccount,
}) {
  const tr = useTranslation();
  const [drag, setDrag] = useState(null);
  const pointer = useRef(null);
  const suppressClick = useRef(false);
  const list = useRef();
  const firstFocusable = tabs.findIndex(tab => tab.historySession
    ? !busy && openingSession !== tab.cli_session_id && !tab.sessionRunningElsewhere
    : ready || tab.kind === "terminal");
  const sidebarDrop = (clientX, clientY, from) => {
    const row = document.elementFromPoint(clientX, clientY)?.closest("[data-tab-id]");
    const to = row?.dataset.tabId;
    if (!to || to === from || row.parentElement !== list.current) return null;
    return { to, after: dropAfter(row, clientY) };
  };
  const finishDrag = (commit, event) => {
    const current = pointer.current;
    if (event && current?.pointerId !== event.pointerId) return;
    pointer.current = null;
    setDrag(null);
    splitDrag.clear();
    if (!current?.moved) return;
    suppressClick.current = true;
    if (!commit) return;
    const { clientX, clientY } = event;
    if (!tabs.find(tab => tab.id === current.id)?.historySession && splitDrag.drop(current.id, clientX, clientY)) return;
    if (onSidebarReorder) {
      const drop = sidebarDrop(clientX, clientY, current.id);
      if (drop) onSidebarReorder(current.id, drop.to, drop.after);
    }
  };
  useEffect(() => {
    if (!drag) return;
    const cancel = (event) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopImmediatePropagation();
      finishDrag(false);
    };
    document.addEventListener("keydown", cancel, true);
    return () => document.removeEventListener("keydown", cancel, true);
  }, [Boolean(drag)]);
  useEffect(() => () => splitDrag.clear(), []);
  const startDrag = (event, tab) => {
    suppressClick.current = false;
    if (busy || (!ready && tab.kind !== "terminal") || event.button !== 0 ||
        !event.isPrimary || event.target.closest(".tab-close, .terminal-row-actions, .session-owner, [role=menu]")) return;
    const button = event.target.closest("button");
    if (reorderedTap(event, button)) return;
    pointer.current = {
      id: tab.id, pointerId: event.pointerId, startX: event.clientX, startY: event.clientY,
    };
    (button || event.currentTarget).setPointerCapture(event.pointerId);
  };
  const moveDrag = (event) => {
    const current = pointer.current;
    // Captured WebKit drags may report buttons=0 before pointerup.
    if (current?.pointerId !== event.pointerId) return;
    const dx = event.clientX - current.startX;
    if (!current.moved && Math.hypot(dx, event.clientY - current.startY) < 5) return;
    current.moved = true;
    const dropSide = tabs.find(tab => tab.id === current.id)?.historySession ? null : splitDrag.hover(current.id, event.clientX, event.clientY);
    const drop = onSidebarReorder && !dropSide ? sidebarDrop(event.clientX, event.clientY, current.id) : null;
    setDrag({ id: current.id, drop });
  };
  const showMenu = (tab, event) => {
    event.preventDefault();
    event.currentTarget.focus();
    event.currentTarget.parentElement.querySelector('.terminal-row-actions [aria-haspopup="menu"]')?.click();
  };
  useEffect(() => {
    list.current
      ?.querySelector('[aria-selected="true"]')
      ?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [active, tabs.length]);
  return (
    <>
      <div
        ref={list}
        role="tablist"
        aria-label={label}
        aria-orientation="vertical" className="sidebar-tabs"
      >
        {tabs.map((tab, index) => {
          const title = tabName(tab, saved, undefined, tr);
          const opening = Boolean(openingSession) && openingSession === tab.cli_session_id;
          const runningElsewhere = tab.sessionRunningElsewhere;
          const runningNotice = tr(tab.sessionClaudeDesktop
            ? "Claude Desktop 占用中，请先在 Claude Desktop 中退出此会话再接续"
            : "其他窗口占用中，退出原会话后可接续");
          const OwnerIcon = tab.sessionClaudeDesktop ? Monitor : TerminalSquare;
          const openError = tab.historySession && sessionOpenError?.id === tab.cli_session_id ? sessionOpenError.message : "";
          const errorID = `session-open-error-${tab.cli_session_id}`;
          return (
            <React.Fragment key={tab.id}>
            <div
              data-tab-id={tab.id}
              data-drop-position={drag?.drop?.to === tab.id ? drag.drop.after ? "after" : "before" : undefined}
              className={`sidebar-tab ${runningElsewhere ? "session-occupied" : ""} ${tab.id === active ? "active" : ""} ${tab.closed ? "ended" : ""} ${drag?.id === tab.id ? "dragging" : ""}`}
              onPointerDown={(event) => startDrag(event, tab)}
              onPointerUpCapture={rememberDragRelease}
              onPointerMove={moveDrag}
              onPointerUp={(event) => finishDrag(true, event)}
              onPointerCancel={event => finishDrag(false, event)}
              onLostPointerCapture={event => finishDrag(false, event)}
              onClickCapture={(event) => {
                if (event.detail && suppressClick.current) {
                  event.preventDefault();
                  event.stopPropagation();
                  suppressClick.current = false;
                }
              }}
            >
              <button
                role={tab.historySession ? undefined : "tab"}
                className={tab.historySession ? "sidebar-session" : undefined}
                aria-busy={opening || undefined}
                aria-describedby={openError ? errorID : undefined}
                aria-description={tab.sessionPaused ? tr("已暂停") : runningElsewhere ? runningNotice : undefined}
                aria-label={tab.claudeLabel ? `${title} · ${tab.claudeLabel}` : title}
                aria-selected={tab.historySession ? undefined : tab.id === active}
                aria-keyshortcuts={[
                  "F2",
                  onSidebarReorder && tabs.length > 1 && "Alt+ArrowUp Alt+ArrowDown",
                ].filter(Boolean).join(" ") || undefined}
                tabIndex={
                  tab.id === active ||
                  (!tabs.some((t) => t.id === active) && index === firstFocusable)
                    ? 0
                    : -1
                }
                disabled={tab.historySession ? busy || opening || runningElsewhere : !ready && tab.kind !== "terminal"}
                title={runningElsewhere ? `${title}\n${runningNotice}` : tab.url ? `${title}\n${tab.url}` : [title, tab.claudeAccountNumber && tr("账号 {0}", tab.claudeAccountNumber), tab.claudeLabel, tab.sessionWorktree && tr("工作树 {0}", tab.sessionWorktree)].filter(Boolean).join(" · ")}
                onClick={() => onSelect(tab.id)}
                onContextMenu={(event) => showMenu(tab, event)}
                onKeyDown={(event) => {
                  if (onSidebarReorder && event.altKey && ["ArrowUp", "ArrowDown"].includes(event.key)) {
                    event.preventDefault();
                    const after = event.key === "ArrowDown";
                    const target = tabs[index + (after ? 1 : -1)];
                    if (target) {
                      onSidebarReorder(tab.id, target.id, after);
                      const button = event.currentTarget;
                      requestAnimationFrame(() => button.focus());
                    }
                    return;
                  }
                  // F2 renames the focused sidebar row through the same handler
                  // as its menu. Only this row button listens, so terminals,
                  // browser pages, editors and form fields keep their own F2.
                  if (event.key === "F2" && !event.repeat &&
                      !event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey) {
                    event.preventDefault();
                    if (!busy) onRename(tab);
                    return;
                  }
                  if (event.key === "F10" && event.shiftKey) {
                    showMenu(tab, event);
                    return;
                  }
                  const prev = "ArrowUp";
                  const next = "ArrowDown";
                  if (![prev, next, "Home", "End"].includes(event.key)) return;
                  event.preventDefault();
                  const buttons = [...list.current.querySelectorAll('[role="tab"], .sidebar-session')];
                  const enabled = buttons.map((button, at) => ({button, at})).filter(item => !item.button.disabled);
                  const from = enabled.findIndex(item => item.at === index);
                  const target = enabled[
                    event.key === "Home"
                      ? 0
                      : event.key === "End"
                        ? enabled.length - 1
                        : (from +
                            (event.key === prev ? -1 : 1) +
                            enabled.length) %
                          enabled.length];
                  target?.button.focus();
                  if (target && !tabs[target.at].historySession) onSelect(tabs[target.at].id, false);
                }}
              >
                <TabIcon kind={tab.kind} favicon={tab.favicon} size={15}
                  agent={tab.terminalKind === "claude" || tab.terminalKind === "claude-login" || Boolean(tab.cli_session_id) || Boolean(tab.claude_account_id)}
                  accountNumber={tab.claudeAccountNumber} />
                <span>{title}</span>
                {tab.claudeLabel && <small className="claude-tab-profile">{tab.claudeLabel}</small>}
                {tab.sessionWorktree && <small className="session-worktree-label">{tr("工作树 {0}", tab.sessionWorktree)}</small>}
                {saved[tab.id]?.pinned && <Pin size={11} className="tab-pin" />}
                {tab.sessionPaused && <small className="session-paused-label">{tr("已暂停")}</small>}
                {tab.kind === "terminal" && !tab.historySession && (tab.closed
                  ? <small className="terminal-state-label">{tr("已结束")}</small>
                  : tab.host_input && <small className="terminal-state-label">{tr("本机控制")}</small>)}
                {!tab.sessionPaused && (opening || tab.sessionActive && !runningElsewhere) &&
                  <LoaderCircle size={13} className="spin session-activity" role="img" aria-label={opening ? tr("正在打开会话") : tr("会话正在运行")} />}
              </button>
              {runningElsewhere &&
                <span className="session-owner" role="img" aria-label={runningNotice} tabIndex={0}>
                  <OwnerIcon size={15} aria-hidden="true" />
                </span>}
                <TerminalRowActions tab={tab} title={title} pinned={saved[tab.id]?.pinned}
                  busy={busy} opening={opening} onPin={onPin} onRename={onRename}
                  onClose={onClose} onArchive={onArchive} onSessionAccount={onSessionAccount} />
            </div>
            {openError && <p id={errorID} className="sidebar-session-open-error" role="alert">{openError}</p>}
            </React.Fragment>
          );
        })}
      </div>
    </>
  );
}
