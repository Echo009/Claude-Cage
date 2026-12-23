import { SidebarActionMenu } from "./sidebar-action-menu";
import { menuAnchor } from "./anchored-menu.mjs";
import { accountBrowsers } from "./account-desktop-state.mjs";
import { desktopTitle } from "./account-desktop-state.mjs";
import { networkLabel } from "./safety-state.mjs";
import { DesktopList, InstanceGroupHeader } from "./account-desktops";
import { rememberDragRelease, reorderedTap } from "./reordered-tap.mjs";
import { HostPluginsNav, HostPluginsSidebar, PluginPagesNav } from "./host-plugins";
import { shortcut } from "./platform.mjs";
import React, { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import {
  CircleAlert,
  FileCode2,
  Folder,
  Globe2,
  SquareArrowOutUpRight,
  Monitor,
  MoreHorizontal,
  Network,
  Palette,
  PanelLeftClose,
  Pencil,
  PencilLine,
  Pin,
  PinOff,
  Plus,
  Power,
  RefreshCw,
  Settings,
  Server,
  SquareTerminal,
  Trash2,
  UsersRound,
} from "lucide-react";
import logo from "./logo.png";
import claudeLogo from "./claude-logo.svg";
import { dropAfter, isClientProjectPath, moveItem, orderedProjects as sortProjects, tabName, projectAppearance, projectName } from "./workspace-state.mjs";
import { ProjectAppearanceDialog, ProjectIcon } from "./project-appearance";
import { WorkspaceTabs } from "./workspace-tabs";
import { detachedHostTerminals, SESSION_PREVIEW_LIMIT, endedTerminalTargets, previewSessionRows, projectSessionRows, runningTerminalTargets, sessionKey, groupProjectSessions } from "./session-order.mjs";
import { AccountMenu } from "./account";
import { useSSHNavigation } from "./remote-hosts";
import { useTranslation } from "./interface-language.mjs";

function TerminalActions({ busy, detached, saved, onSelect, onStopOne, onClear, onStop }) {
  const tr = useTranslation();
  const [menu, setMenu] = useState(null);
  const label = tr("{0} 的操作", tr("终端"));
  return <>
    <button type="button" className="icon-button terminal-actions-trigger"
      aria-label={label} title={label} aria-haspopup="menu" aria-expanded={Boolean(menu)}
      aria-controls={menu ? "terminal-actions" : undefined} disabled={busy}
      onClick={event => setMenu(menu ? null : menuAnchor(event))}>
      <MoreHorizontal size={15} />
    </button>
    {menu && <SidebarActionMenu id="terminal-actions" menu={menu} label={label} onClose={() => setMenu(null)}>
      {detached.map(tab => {
        const name = "#" + tab.generation + " · " + tabName(tab, saved, undefined, tr);
        return <React.Fragment key={tab.id}>
          <button type="button" role="menuitem" disabled={busy} title={name + " · " + tab.workspace}
            onClick={() => onSelect(tab.id)}>
            <SquareTerminal size={15} /><span>{tr("接回 {0}", name)}</span>
          </button>
          <button type="button" role="menuitem" className="menu-item-danger" disabled={busy} title={name + " · " + tab.workspace}
            onClick={() => onStopOne(menu.anchor, tab, name)}>
            <Power size={15} /><span>{tr("停止 {0}", name)}</span>
          </button>
        </React.Fragment>;
      })}
      {onClear && <button type="button" role="menuitem" disabled={busy}
        onClick={() => { menu.anchor.focus(); onClear(); }}>
        <Trash2 size={15} />{tr("清除已结束的终端")}
      </button>}
      {onStop && <button type="button" role="menuitem" className="menu-item-danger" disabled={busy}
        onClick={() => onStop(menu.anchor)}>
        <Power size={15} />{tr("停止全部运行中的终端")}
      </button>}
    </SidebarActionMenu>}
  </>;
}

function ProjectActionMenu({
  menu,
  project,
  pinned,
  clientShare,
  ready,
  busy,
  onClose,
  onEditor,
  onPin,
  onRename,
  onAppearance,
  onEdit,
  onRemove,
}) {
  const tr = useTranslation();

  return (
    <SidebarActionMenu id="project-action-menu" menu={menu} label={tr("{0} 的操作", project)} onClose={onClose}>
      <button
        type="button"
        role="menuitem"
        title={tr("在 code-server 中打开项目目录")}
        disabled={!ready || busy}
        onClick={() => onEditor?.()}
      >
        <FileCode2 size={15} aria-hidden="true" />
        {tr("打开文件")}
      </button>
      <button
        type="button"
        role="menuitem"
        disabled={busy || !onPin}
        onClick={() => onPin?.()}
      >
        {pinned ? <PinOff size={15} aria-hidden="true" /> : <Pin size={15} aria-hidden="true" />}
        {pinned ? tr("取消置顶") : tr("置顶")}
      </button>
      <button
        type="button"
        role="menuitem"
        disabled={busy || clientShare || !onRename}
        onClick={() => onRename?.()}
      >
        <Pencil size={15} aria-hidden="true" />
        {tr("重命名")}
      </button>
      <button
        type="button"
        role="menuitem"
        disabled={busy || !onAppearance}
        onClick={() => onAppearance?.()}
      >
        <Palette size={15} aria-hidden="true" />
        {tr("外观")}
      </button>
      <button
        type="button"
        role="menuitem"
        disabled={busy || !ready || clientShare || !onEdit}
        onClick={() => onEdit?.()}
      >
        <PencilLine size={15} aria-hidden="true" />
        {tr("编辑项目")}
      </button>
      <div className="menu-separator" role="separator" />
      <button
        type="button"
        role="menuitem"
        className="menu-item-danger"
        disabled={busy || clientShare || !onRemove}
        onClick={() => onRemove?.()}
      >
        <Trash2 size={15} aria-hidden="true" />
        {tr("移除项目")}
      </button>
    </SidebarActionMenu>
  );
}

function BrowserRow({ item, name, selected, disabled, model, actions, onOpen, onClaudeWeb, onStatus, flat = false }) {
  const tr = useTranslation();
  const [menu, setMenu] = useState(null);
  const { loginWindows, enrollmentID, enrollmentAccountID, authorizeAccount, cancelAccountLogin } = actions;
  const shortcut = tr("打开 claude.ai") + (item ? " · " + name : "");
  const label = tr("{0} 的操作", name);
  const id = "browser-actions-" + (item?.id || "default");
  const enrolling = Boolean(item && enrollmentID && enrollmentAccountID === item.account_id);
  const authorizing = item && loginWindows.some(entry => entry.id === item.id);
  const canAuthorize = item?.account_id && !item.unassigned && !item.account_bound && !authorizing;
  const canSplit = model?.panes.length > 1 && model.panes.some(pane => pane.id === item?.id);
  const canStop = item?.browser_only && item.running;
  const hasMenu = !disabled;
  const main = flat || !item;
  return <div className={"account-desktop-row browser-instance-row" + (selected ? " active" : "")}
    onContextMenu={hasMenu ? event => { event.preventDefault(); setMenu(menuAnchor(event, event.currentTarget.querySelector(".sidebar-link"))); } : undefined}>
    <button className="sidebar-link" title={name} aria-label={main ? tr("打开浏览器") : name}
      aria-current={selected ? "page" : undefined} disabled={disabled}
      onClick={() => { setMenu(null); onOpen(); }}
      aria-keyshortcuts={hasMenu ? "Shift+F10" : undefined}
      onKeyDown={event => {
        if (hasMenu && (event.key === "ContextMenu" || (event.shiftKey && event.key === "F10"))) {
          event.preventDefault();
          setMenu(menuAnchor(event));
        }
      }}>
      <Globe2 size={main ? 17 : 16} /><span className={main ? "instance-group-label" : "account-desktop-label"}>{main ? tr("浏览器") : name}</span>
      {item?.browser_only && item.running && <span className="account-desktop-status" aria-hidden="true">●</span>}
    </button>
    {(item || onClaudeWeb) && <button type="button" className="icon-button" aria-label={shortcut} title={shortcut} disabled={disabled}
      onClick={item ? () => model.act(item, "browser-claude") : onClaudeWeb}>
      <img src={claudeLogo} width="17" height="17" alt="" />
    </button>}
    {menu && hasMenu && <SidebarActionMenu id={id} menu={menu} label={label} onClose={() => setMenu(null)}>
      <button role="menuitem" onClick={() => document.dispatchEvent(new CustomEvent("cage-show-favorites", { detail: item }))}>
        <Folder size={15} />{tr("收藏夹")}
      </button>
      {canAuthorize && <button role="menuitem" disabled={disabled || Boolean(enrollmentID)}
        onClick={() => authorizeAccount(item.account_id, true).catch(error => onStatus(error.message))}>
        <SquareTerminal size={15} />{tr("授权 Code")}
      </button>}
      {authorizing && <button role="menuitem" disabled={disabled}
        onClick={() => model.act(item, "browser-resume")}><SquareArrowOutUpRight size={15} />{tr("返回 Code 授权页")}</button>}
      {enrolling && <button role="menuitem" disabled={disabled}
        onClick={() => cancelAccountLogin().catch(error => onStatus(error.message))}><CircleAlert size={15} />{tr("取消授权")}</button>}
      {canSplit &&
        <button role="menuitem" disabled={disabled} onClick={() => model.hidePane(item.id)}><Monitor size={15} />{tr("退出分屏")}</button>}
      {canStop && <button role="menuitem" disabled={disabled || authorizing || enrolling}
        onClick={() => model.act(item, "stop", false, false, menu.anchor)}><Power size={15} />{tr("关闭实例")}</button>}
    </SidebarActionMenu>}
  </div>;
}

export function WorkspaceSidebar({
  workspace,
  projects,
  projectGroups = [],
  projectOrder = [],
  pinnedProjects = [],
  projectAppearances = {},
  tabs,
  sessions = [],
  sessionError,
  sessionRefreshing,
  onSessionRefresh,
  onProjectRefresh,
  projectRefreshing,
  onSessionOpen,
  openingSession,
  sessionOpenError,
  onSessionAccount,
  onSessionArchive,
  onSessionPin,
  onSessionRename,
  saved,
  active,
  home,
  busy,
  ready,
  running,
  runtimeLabel,
  network,
  onHome,
  onOpenProject,
  onProjectSelect,
  onProjectReorder,
  onProjectPin,
  onProjectRename,
  onProjectAppearance,
  onProjectEdit,
  onProjectRemove,
  onSelect,
  onClose,
  onRename,
  onPin,
  onDismissEndedTerminals,
  onStopRunningTerminals,
  onSessionReorder,
  splitDrag,
  onNewTerminal,
  terminalMenuAt,
  onBrowser,
  onTailscale,
  tailscaleOpen,
  plugins,
  onClaudeAccounts,
  claudeAccountsOpen,
  onClaudeWeb,
  onClaudeDesktop,
  defaultDesktopRunning,
  onDefaultDesktopStop,
  accountDesktops,
  browserActions,
  desktopOpen,
  onEditor,
  onSettings,
  onAccountConfirm,
  onAccountStatus,
  onSafety,
  onCollapse,
  updateAction,
}) {
  const tr = useTranslation();
  const ssh = useSSHNavigation();
  const [collapsed, setCollapsed] = useState({});
  const [browsersOpen, setBrowsersOpen] = useState(false);
  const browsers = accountBrowsers(accountDesktops?.catalog);
  const blockedBrowser = !ready || busy || Boolean(accountDesktops?.pending);
  const openBrowser = async (claude = false) => {
    if (accountDesktops && !accountDesktops.catalog) {
      const next = await accountDesktops.getCatalog();
      if (!next) return;
      const choices = accountBrowsers(next);
      if (choices.length > 1) return setBrowsersOpen(true);
      if (choices.length === 1) return claude
        ? accountDesktops.act(choices[0], "browser-claude")
        : accountDesktops.selectBrowser(choices[0]);
    }
    return claude ? onClaudeWeb() : onBrowser();
  };
  const browserRow = item => <BrowserRow key={item.id} item={item} flat={browsers.length === 1}
    name={item.account_id ? desktopTitle(item) : tr("浏览器")}
    selected={desktopOpen && accountDesktops.panes.some(p => p.id === item.id && accountDesktops.isBrowser(p))}
    disabled={blockedBrowser} model={accountDesktops} actions={browserActions}
    onOpen={() => accountDesktops.selectBrowser(item)} onStatus={onAccountStatus} />;
  const [allSessionsShown, setAllSessionsShown] = useState({});
  const [projectMenu, setProjectMenu] = useState(null);
  const [appearanceFor, setAppearanceFor] = useState("");
  const sessionBaseline = useRef(new Map());
  const scroll = useRef(null);
  const projectPointer = useRef(null);
  const suppressProjectClick = useRef(false);
  const [projectDrag, setProjectDrag] = useState(null);
  const pinnedSet = new Set(pinnedProjects);
  const orderedProjects = sortProjects(projects, projectOrder, pinnedProjects);
  const catalog = useMemo(() => groupProjectSessions(projects, projectGroups, tabs, sessions),
    [projects, projectGroups, tabs, sessions]);
  const moveProject = (from, to, after) => {
    if (pinnedSet.has(from) !== pinnedSet.has(to)) return;
    const order = moveItem(orderedProjects, from, to, after);
    if (order !== orderedProjects) onProjectReorder(order);
  };
  const projectDrop = (event, from) => {
    const section = document.elementFromPoint(event.clientX, event.clientY)?.closest("[data-sidebar-project]");
    const to = section?.dataset.sidebarProject;
    if (!to || to === from || pinnedSet.has(from) !== pinnedSet.has(to) || !scroll.current?.contains(section)) return null;
    return { to, after: dropAfter(section.querySelector(".project-heading"), event.clientY) };
  };
  const endProjectDrag = (event, commit = false) => {
    const current = projectPointer.current;
    if (!current || current.pointerId !== event.pointerId) return;
    projectPointer.current = null;
    if (!current.moved) return;
    suppressProjectClick.current = true;
    setProjectDrag(null);
    const drop = commit && projectDrop(event, current.path);
    if (drop) moveProject(current.path, drop.to, drop.after);
  };
  const openProjectMenu = (path, origin) => {
    setProjectMenu((current) => !origin.point && current?.path === path ? null : { path, ...origin });
  };
  useEffect(() => {
    if (projectMenu && !projects.includes(projectMenu.path)) setProjectMenu(null);
    if (appearanceFor && !projects.includes(appearanceFor)) setAppearanceFor("");
  }, [projectMenu, appearanceFor, projects]);
  const closeAppearance = () => {
    const path = appearanceFor;
    setAppearanceFor("");
    // Return focus to the row's "..." button; compare datasets instead of building a selector from the path.
    requestAnimationFrame(() => [...document.querySelectorAll("[data-sidebar-project]")]
      .find(node => node.dataset.sidebarProject === path)?.querySelector(".project-more-button")?.focus());
  };
  useEffect(() => {
    if (!projectDrag) return;
    const cancel = event => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      event.stopImmediatePropagation();
      endProjectDrag(projectPointer.current);
    };
    document.addEventListener("keydown", cancel, true);
    return () => document.removeEventListener("keydown", cancel, true);
  }, [Boolean(projectDrag)]);
  const activeFolder = tabs.find((tab) => tab.id === active)?.workspace;
  const activeWorkspace = projectGroups.find(group => group.folders.includes(activeFolder))?.workspace || activeFolder;
  useEffect(() => {
    if (activeWorkspace)
      setCollapsed((previous) => ({ ...previous, [activeWorkspace]: false }));
  }, [active, activeWorkspace]);
  if (ssh?.expanded) return null;
  const healthy = ready && network.healthy;
  // Terminals whose project was removed still count toward the host limit and must stay closable.
  const otherTerminals = projectSessionRows(catalog.otherTerminals, [], saved, undefined, sessionBaseline.current);
  const detached = detachedHostTerminals(tabs);
  const clearEnded = endedTerminalTargets(tabs).length > 0 && onDismissEndedTerminals;
  const stopAll = runningTerminalTargets(tabs).length > 1 && onStopRunningTerminals;
  const mainSidebar = (
    <aside className="workspace-sidebar" aria-label={tr("项目与终端")} inert={plugins?.open}>
      <div className="sidebar-top">
        <button
          type="button"
          className={`sidebar-brand ${home ? "selected" : ""}`}
          onClick={onHome}
          aria-label={tr("工作台")}
          aria-current={home ? "page" : undefined}
          title={tr("工作台")}
        >
          <img className="brand-logo" src={logo} alt="" />
          <span>Cage</span>
        </button>
        <button
          className="icon-button"
          onClick={onCollapse}
          aria-label={tr("收起侧栏")}
          title={tr("收起侧栏")}
        >
          <PanelLeftClose size={17} />
        </button>
      </div>
      <nav className="sidebar-navigation" aria-label={tr("主导航")}>
        {ssh && <button className="sidebar-link ssh-navigation" onClick={ssh.open} aria-label={tr("SSH 主机")}><Server size={17} />SSH</button>}
        <div className="account-desktop-nav browser-nav">
          {!browsers.length ? <BrowserRow name={tr("浏览器")} selected={false} disabled={blockedBrowser}
            actions={browserActions} onOpen={() => openBrowser()} onClaudeWeb={() => openBrowser(true)} /> :
            browsers.length === 1 ? browserRow(browsers[0]) : <>
            <InstanceGroupHeader icon={Globe2} label={tr("浏览器")} accessibleLabel={tr("浏览器")}
              expanded={browsersOpen} active={!browsersOpen && desktopOpen && accountDesktops.panes.some(accountDesktops.isBrowser)}
              onToggle={() => setBrowsersOpen(open => !open)} />
            {browsersOpen && <div className="account-desktop-list">{browsers.map(browserRow)}</div>}
          </>}
        </div>
        {accountDesktops ? (
          <DesktopList
            model={accountDesktops}
            disabled={!running || busy}
            selected={desktopOpen && (!accountDesktops.panes.length || accountDesktops.panes.some(p => !accountDesktops.isBrowser(p)))}
            defaultRunning={defaultDesktopRunning}
            onDefault={onClaudeDesktop}
            onDefaultStop={onDefaultDesktopStop}
          />
        ) : (
          <div className={`account-desktop-row ${desktopOpen ? "active" : ""}`}>
            <button
              className="sidebar-link"
              onClick={onClaudeDesktop}
              disabled={!running || busy}
            >
              <Monitor size={17} />
              Claude Desktop
              {defaultDesktopRunning ? <span className="account-desktop-status" aria-hidden="true">●</span> : null}
            </button>
            {defaultDesktopRunning && onDefaultDesktopStop && (
              <div className="terminal-row-actions" role="group" aria-label={tr("{0} 的操作", "Claude Desktop")}>
                <button
                  type="button"
                  className="icon-button"
                  aria-label={tr("关闭应用")}
                  title={tr("关闭应用")}
                  disabled={!running || busy}
                  onClick={(event) => onDefaultDesktopStop(null, event.currentTarget)}
                >
                  <Power size={14} />
                </button>
              </div>
            )}
          </div>
        )}
        <button className={`sidebar-link ${claudeAccountsOpen ? "selected" : ""}`} onClick={onClaudeAccounts}
          aria-current={claudeAccountsOpen ? "page" : undefined}>
          <UsersRound size={17} />{tr("Claude 账号管理")}
        </button>
        {(plugins || onTailscale) && (
          <>
            <div className="sidebar-nav-divider" aria-hidden="true" />
            {plugins && <HostPluginsNav open={plugins.open} onOpen={plugins.onOpen} />}
            {onTailscale && <button className={`sidebar-link ${tailscaleOpen ? "selected" : ""}`} aria-current={tailscaleOpen ? "page" : undefined} onClick={onTailscale} aria-label={tr("打开 Tailscale")}><Network size={17} />Tailscale</button>}
            {plugins?.pages?.length > 0 && (
              <PluginPagesNav
                pages={plugins.pages}
                selected={plugins.pageOpen}
                floatingOpen={plugins.floatingOpen}
                desktopRunning={plugins.desktopRunning}
                disabled={!running}
                onOpen={plugins.onView}
                onDesktopStop={plugins.onDesktopStop}
              />
            )}
          </>
        )}
      </nav>
      <div className="sidebar-scroll" ref={scroll}>
        <div className="sidebar-section-heading">
          <span>{tr("项目")}</span>
          <span className="sidebar-section-actions">
            {(clearEnded || stopAll || detached.length > 0) && <TerminalActions busy={busy} detached={detached}
              saved={saved} onSelect={onSelect} onStopOne={onStopRunningTerminals} onClear={clearEnded} onStop={stopAll} />}
            {onProjectRefresh && (
              <button
                className="icon-button"
                onClick={onProjectRefresh}
                aria-label={tr("刷新项目文件")}
                title={tr("刷新项目文件：让环境立即看到在本机上所做的改动")}
                disabled={busy || !running || projectRefreshing}
              >
                <RefreshCw size={14} className={projectRefreshing ? "spin" : undefined} />
              </button>
            )}
            <button
              className="icon-button"
              onClick={() => onOpenProject()}
              aria-label={tr("添加项目")}
              title={tr("添加项目")}
              disabled={busy}
            >
              <Plus size={15} />
            </button>
          </span>
        </div>
        {sessionError && (
          <div className="sidebar-session-error">
            <div role="alert">
              <div className="sidebar-session-error-heading">
                <CircleAlert size={16} aria-hidden="true" />
                <strong>{tr("会话列表暂未更新")}</strong>
              </div>
              <p>{sessionError}</p>
            </div>
            <button
              onClick={onSessionRefresh}
              disabled={sessionRefreshing || busy || !running}
              aria-busy={sessionRefreshing || undefined}
            >
              <RefreshCw size={14} aria-hidden="true" />
              {sessionRefreshing ? tr("正在读取…") : tr("重新读取会话")}
            </button>
          </div>
        )}
        {orderedProjects.map((path, index) => {
          const { folders, tabs: projectTabs, sessions: history } = catalog.byProject.get(path);
          const project = projectName(path, projectGroups);
          const pinned = pinnedSet.has(path);
          const appearance = projectAppearance(projectAppearances, path);
          const rows = projectSessionRows(projectTabs, history, saved, saved.sessionOrder?.[path], sessionBaseline.current);
          const rowMetadata = { ...saved };
          for (const row of rows) rowMetadata[row.id] = { ...saved[row.id], pinned: row.sessionPinned };
          const expanded = !collapsed[path];
          const showAllSessions = Boolean(allSessionsShown[path]);
          const visibleRows = previewSessionRows(rows, active, showAllSessions);
          return (
            <section
              className="sidebar-project"
              key={path}
              aria-label={tr("项目 {0}", (project))}
              data-sidebar-project={path}
              data-project-pinned={pinned || undefined}
              data-project-color={appearance.color || undefined}
              data-project-icon={appearance.icon || undefined}
              data-drop-position={projectDrag?.drop?.to === path ? projectDrag.drop.after ? "after" : "before" : undefined}
              data-project-dragging={projectDrag?.from === path || undefined}
            >
              <div
                className={`project-heading ${folders.includes(workspace) ? "current-project" : ""}`}
              >
                <button
                  className="project-disclosure"
                  title={folders.join("\n")}
                  aria-expanded={expanded}
                  aria-keyshortcuts={projects.length > 1 ? "Alt+ArrowUp Alt+ArrowDown" : undefined}
                  onContextMenu={event => {
                    if (busy) return;
                    event.preventDefault();
                    const more = event.currentTarget.parentElement?.querySelector(".project-more-button") || event.currentTarget;
                    openProjectMenu(path, menuAnchor(event, more));
                  }}
                  onPointerUpCapture={rememberDragRelease}
                  onPointerDown={event => {
                    if (event.button !== 0 || !event.isPrimary) return;
                    suppressProjectClick.current = false;
                    if (projects.length < 2 || reorderedTap(event)) return;
                    projectPointer.current = { path, pointerId: event.pointerId, x: event.clientX, y: event.clientY };
                    event.currentTarget.setPointerCapture(event.pointerId);
                  }}
                  onPointerMove={event => {
                    const current = projectPointer.current;
                    if (!current || current.pointerId !== event.pointerId) return;
                    if (!event.buttons) return endProjectDrag(event);
                    if (!current.moved && Math.hypot(event.clientX - current.x, event.clientY - current.y) < 5) return;
                    current.moved = true;
                    setProjectDrag({ from: path, drop: projectDrop(event, path) });
                  }}
                  onPointerUp={event => endProjectDrag(event, true)}
                  onPointerCancel={endProjectDrag}
                  onLostPointerCapture={endProjectDrag}
                  onKeyDown={event => {
                    if ((event.key === "F10" && event.shiftKey) || event.key === "ContextMenu") {
                      if (busy) return;
                      event.preventDefault();
                      const more = event.currentTarget.parentElement?.querySelector(".project-more-button") || event.currentTarget;
                      openProjectMenu(path, { anchor: more });
                      return;
                    }
                    if (!event.altKey || !["ArrowUp", "ArrowDown"].includes(event.key)) return;
                    event.preventDefault();
                    const after = event.key === "ArrowDown";
                    const target = orderedProjects[index + (after ? 1 : -1)];
                    if (target && pinnedSet.has(target) === pinned) {
                      moveProject(path, target, after);
                      const button = event.currentTarget;
                      requestAnimationFrame(() => button.focus());
                    }
                  }}
                  onClick={event => {
                    if (event.detail && suppressProjectClick.current) {
                      suppressProjectClick.current = false;
                      return;
                    }
                    setCollapsed((previous) => ({
                      ...previous,
                      [path]: expanded,
                    }));
                    setAllSessionsShown((previous) => ({ ...previous, [path]: false }));
                    onProjectSelect(path);
                  }}
                >
                  <ProjectIcon icon={appearance.icon} expanded={expanded} />
                  <span>{project}</span>
                  {pinned && <Pin size={11} className="project-pin" aria-label={tr("已置顶")} />}
                </button>
                <button
                  className="icon-button"
                  aria-label={tr("在 {0} 新建终端", (project))}
                  title={tr("新建终端")}
                  aria-haspopup="menu"
                  data-terminal-location={path}
                  disabled={!running || busy}
                  onClick={(event) => {
                    setProjectMenu(null);
                    onNewTerminal(path, menuAnchor(event));
                  }}
                >
                  <SquareTerminal size={15} />
                </button>
                <button
                  type="button"
                  className="icon-button project-more-button"
                  aria-label={tr("{0} 的操作", (project))}
                  title={tr("{0} 的操作", (project))}
                  aria-haspopup="menu"
                  aria-expanded={projectMenu?.path === path}
                  aria-controls={projectMenu?.path === path ? "project-action-menu" : undefined}
                  disabled={busy}
                  onClick={(event) => openProjectMenu(path, menuAnchor(event))}
                >
                  <MoreHorizontal size={15} />
                </button>
              </div>
              {terminalMenuAt(path)}
              {expanded && folders.length > 1 && <div className="sidebar-project-folders" aria-label={tr("{0} 的文件夹", (project))}>
                {folders.map((folder, index) => <button key={folder} title={folder} disabled={!ready || busy} onClick={() => onEditor(folder)} aria-label={tr("打开文件夹 {0} 的编辑器", (projectName(folder)))}><Folder size={13} /><span>{projectName(folder)}</span>{index === 0 && <small>{tr("默认")}</small>}</button>)}
              </div>}
              <div
                className={`project-children ${expanded ? "expanded" : ""}`}
                inert={!expanded}
              >
                <div>
                  {!!rows.length && (
                    <WorkspaceTabs
                      tabs={visibleRows}
                      saved={rowMetadata}
                      openingSession={openingSession}
                      sessionOpenError={sessionOpenError}
                      onSessionAccount={onSessionAccount}
                      active={home || desktopOpen ? "" : active}
                      label={tr("{0} 的终端", (project))}
                      busy={busy}
                      ready={ready}
                      onSelect={(id, ...args) => {
                        const row = rows.find(row => row.id === id);
                        if (row?.historySession) onSessionOpen(row.historySession);
                        else onSelect(id, ...args);
                      }}
                      onClose={(row, anchor) => row.historySession ? onSessionArchive(row.historySession, anchor) : onClose(row, anchor)}
                      onRename={row => row.historySession ? onSessionRename(row.historySession) : onRename(row)}
                      onPin={id => {
                        const row = rows.find(row => row.id === id);
                        if (row?.historySession) onSessionPin(row.historySession);
                        else onPin(id);
                      }}
                      onSidebarReorder={(from, to, after) => {
                        const keys = rows.map(sessionKey);
                        const keyFor = id => {
                          const row = rows.find(row => row.id === id);
                          return row && sessionKey(row);
                        };
                        const order = moveItem(keys, keyFor(from), keyFor(to), after);
                        if (order !== keys) onSessionReorder(path, order);
                      }}
                      splitDrag={splitDrag}
                    />
                  )}
                  {(showAllSessions ? rows.length > SESSION_PREVIEW_LIMIT : rows.length > visibleRows.length) && (
                    <button
                      className="project-session-toggle"
                      aria-expanded={showAllSessions}
                      onClick={() => setAllSessionsShown((previous) => ({
                        ...previous,
                        [path]: !showAllSessions,
                      }))}
                    >
                      {showAllSessions ? tr("收起显示") : tr("展开显示")}
                    </button>
                  )}
                  {!rows.length && !running && (
                    <p className="sidebar-empty">{tr("启动后可新建终端")}</p>
                  )}
                </div>
              </div>
            </section>
          );
        })}
        {!!otherTerminals.length && (
          <section className="sidebar-project sidebar-other-terminals" aria-label={tr("其他终端")}>
            <div className="sidebar-section-heading"><span>{tr("其他终端")}</span></div>
            <WorkspaceTabs
              tabs={otherTerminals}
              saved={saved}
              active={home || desktopOpen ? "" : active}
              label={tr("其他终端")}
              busy={busy}
              ready={ready}
              onSelect={onSelect}
              onClose={onClose}
              onRename={onRename}
              onPin={onPin}
              splitDrag={splitDrag}
            />
          </section>
        )}
        {!projects.length && (
          <p className="sidebar-empty">{tr("打开本地文件夹开始工作")}</p>
        )}
      </div>
      <div className="sidebar-bottom">
        <button className="sidebar-status" onClick={onSafety}>
          <i className={`status-dot ${network.dnsUnavailable ? "warning" : network.mode}`} />
          <span>{healthy ? tr("环境运行正常") : ready && network.dnsUnavailable ? networkLabel(network, tr) : runtimeLabel}</span>
        </button>
        <div className="sidebar-footer-actions">
          <AccountMenu onSettings={onSettings} onConfirm={onAccountConfirm} onStatus={onAccountStatus} busy={busy} />
          <button className="icon-button" aria-label={tr("设置")} title={`${tr("设置")} ${shortcut("⌘,")}`} onClick={() => onSettings("keyboard")}><Settings size={17} /></button>
          {updateAction}
        </div>
      </div>
    </aside>
  );
  const activeProjectMenu = projectMenu && projects.includes(projectMenu.path) ? (
    <ProjectActionMenu
      menu={projectMenu}
      project={projectName(projectMenu.path, projectGroups)}
      pinned={pinnedSet.has(projectMenu.path)}
      clientShare={isClientProjectPath(projectMenu.path)}
      ready={ready}
      busy={busy}
      onClose={() => setProjectMenu(null)}
      onEditor={() => onEditor(projectMenu.path)}
      onPin={onProjectPin ? () => onProjectPin(projectMenu.path) : undefined}
      onRename={onProjectRename ? () => onProjectRename(projectMenu.path) : undefined}
      onAppearance={onProjectAppearance ? () => setAppearanceFor(projectMenu.path) : undefined}
      onEdit={onProjectEdit ? () => onProjectEdit(projectMenu.path) : undefined}
      onRemove={onProjectRemove ? () => onProjectRemove(projectMenu.path) : undefined}
    />
  ) : null;
  return (
    <div className="workspace-sidebar-stack">
      {mainSidebar}
      {activeProjectMenu}
      {appearanceFor && onProjectAppearance && projects.includes(appearanceFor) && createPortal(
        <ProjectAppearanceDialog
          key={appearanceFor}
          path={appearanceFor}
          project={projectName(appearanceFor, projectGroups)}
          saved={projectAppearances}
          onClose={closeAppearance}
          onSave={value => {
            if (onProjectAppearance(appearanceFor, value)) closeAppearance();
          }}
        />,
        document.body,
      )}
      {plugins && <HostPluginsSidebar visible={plugins.open} model={plugins.model} page={plugins.page} onPage={plugins.onPage}
        onBack={plugins.onBack} onConfirm={plugins.onConfirm} />}
    </div>
  );
}
