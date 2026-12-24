import { menuAnchor } from "./anchored-menu.mjs";
import React from "react";
import { Columns2, Rows2, ChevronRight, FolderOpen,
  Maximize2, PanelLeftOpen, X } from "lucide-react";
import { tabName } from "./workspace-state.mjs";
import { isMac, shortcut } from "./platform.mjs";
import logo from "./logo.png";
import { useTranslation } from "./interface-language.mjs";

export const ExpandSidebar = ({ onClick }) => { const tr = useTranslation(); return  <button className="icon-button sidebar-expand"
  aria-label={tr("展开侧栏")} onClick={onClick}>
  <img className="sidebar-expand-logo" src={logo} alt="" />
  <PanelLeftOpen className="sidebar-expand-icon" size={18} />
</button>; };

export const ExpandPane = ({ onClick }) => { const tr = useTranslation(); return  <button className="icon-button expand-pane"
  aria-label={tr("退出分屏")} title={tr("在整个工作区显示此页")} onClick={onClick}><Maximize2 size={14} /></button>; };

export function TerminalHeader({ tab, tabs, contentWorkspace, project, metadata, terminalDetail, terminalDetailHint,
  accountControl, onHome, canSplit, onSplit, busy, onClose, sidebarButton, exitButton, location, triggerRef, menu }) {
  const tr = useTranslation();
  return <header className="chrome terminal-chrome">
    <div className="content-heading">
      {sidebarButton}
      <div className="content-breadcrumb">
        <button
          onClick={onHome}
          title={contentWorkspace}
          data-terminal-location={location}
          ref={triggerRef}
        >
          <FolderOpen size={15} />
          <span className={tabs ? "sr-only" : undefined}>{project}</span>
        </button>
        {tabs || (tab && <>
          <ChevronRight size={13} />
          <span className="current-title" title={tabName(tab, metadata, project, tr)}>
            {tabName(tab, metadata, project, tr)}
          </span>
        </>)}
        {terminalDetail && <span className="terminal-detail" title={terminalDetailHint}>{terminalDetail}</span>}
      </div>
      <div className="heading-actions">
        {accountControl}
        {canSplit && <>
          <button type="button" className="icon-button" title={tr("向右拆分")} aria-label={tr("向右拆分")}
            aria-haspopup="menu" data-terminal-location={location + "-right"} disabled={busy}
            onClick={event => onSplit("right", menuAnchor(event))}><Columns2 size={15} /></button>
          <button type="button" className="icon-button" title={tr("向下拆分")} aria-label={tr("向下拆分")}
            aria-haspopup="menu" data-terminal-location={location + "-bottom"} disabled={busy}
            onClick={event => onSplit("bottom", menuAnchor(event))}><Rows2 size={15} /></button>
        </>}
        {tab && (
          <button
            className="icon-button"
            aria-label={tr("关闭当前标签")}
            title={`${tr("关闭当前标签")} ${shortcut(isMac ? "⌘W" : "⌘⇧W")}`}
            onClick={onClose}
            disabled={busy}
          >
            <X size={16} />
          </button>
        )}
        {exitButton}
      </div>
    </div>
    {menu}
    {busy && <div className="progress-line" />}
  </header>;
}
