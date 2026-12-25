import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import {
  ArrowLeft, ArrowRight, Clock3, Fingerprint, Globe2, Languages, LoaderCircle, Monitor, Plus, Power, RotateCw, Search, ShieldCheck, X,
} from "lucide-react";
import { runtimeSocketURL } from "./client-context.mjs";
import { normalizeURL } from "./api";
import { isValidSuggestionURL } from "./browser-omnibox.mjs";
import { primaryModifier, shortcutKey } from "./platform.mjs";
import { useTranslation } from "./interface-language.mjs";
import { BrowserUploads } from "./browser-uploads";
import { BrowserDownloads } from "./browser-downloads";
import { BrowserSurface } from "./host-browser-input";
import "./host-browser.css";

function IconButton({ label, icon: Icon, ...props }) {
  return <button type="button" className="icon-button" title={label} aria-label={label} {...props}><Icon size={16} /></button>;
}

function useBrowser(visible, online, control) {
  const socket = useRef();
  const current = useRef();
  const canvas = useRef();
  const surface = useRef();
  const keyboard = useRef();
  const shown = useRef(visible);
  const [view, setView] = useState({ type: "starting" });
  const [notice, setNotice] = useState("");
  const [attempt, setAttempt] = useState(0);
  const send = useCallback(message => {
    const ws = socket.current;
    if (ws?.readyState !== WebSocket.OPEN) return;
    // Reject large pastes locally before they can close the socket and every tab.
    const limit = 2 << 20;
    if (message.text?.length > limit || message.url?.length > limit) return setNotice("size");
    const data = JSON.stringify(message);
    if (data.length > limit / 3 && new TextEncoder().encode(data).length > limit) return setNotice("size");
    ws.send(data);
  }, []);
  const syncView = useCallback(() => {
    const box = surface.current;
    const width = box?.clientWidth || 0, height = box?.clientHeight || 0;
    send({ type: "view", width, height, visible: Boolean(shown.current && width && height) });
  }, [send]);
  useLayoutEffect(() => {
    shown.current = visible;
    syncView();
    const observer = new ResizeObserver(syncView);
    observer.observe(surface.current);
    return () => observer.disconnect();
  }, [visible, syncView]);
  useEffect(() => {
    if (!notice) return;
    const id = setTimeout(() => setNotice(""), 4000);
    return () => clearTimeout(id);
  }, [notice]);
  const retry = useCallback(() => { setView({ type: "starting" }); setAttempt(n => n + 1); }, []);
  const lastOnline = useRef(online);
  useEffect(() => {
    if (visible && online && !lastOnline.current && view.type === "error" && ["network", "disconnect"].includes(view.code)) retry();
    if (!online || visible) lastOnline.current = online;
  }, [online, visible, view, retry]);
  useEffect(() => {
    const ws = new WebSocket(runtimeSocketURL("/host-browser"));
    socket.current = ws;
    ws.onopen = syncView;
    ws.onmessage = async ({ data }) => {
      if (socket.current !== ws) return;
      if (typeof data === "string") {
        const message = JSON.parse(data);
        if (message.type === "selection") { void control.current?.selection(message); return; }
        if (message.type === "notice") { setNotice(message.code); return; }
        if (message.active !== current.current) {
          current.current = message.active;
          const target = canvas.current;
          target.getContext("2d").clearRect(0, 0, target.width, target.height);
        }
        setView(message);
        return;
      }
      const tab = current.current;
      let bitmap;
      try {
        if (!shown.current) return;
        bitmap = await createImageBitmap(data);
        const target = canvas.current;
        if (!target || socket.current !== ws || tab !== current.current || !shown.current) return;
        if (target.width !== bitmap.width) target.width = bitmap.width;
        if (target.height !== bitmap.height) target.height = bitmap.height;
        target.getContext("2d").drawImage(bitmap, 0, 0);
      } catch {
        if (socket.current === ws) ws.close();
      } finally {
        bitmap?.close();
        if (socket.current === ws) send({ type: "ack", tab });
      }
    };
    ws.onclose = () => {
      if (socket.current === ws) setView(last => last.type === "error" ? last : { type: "error", code: "disconnect" });
    };
    return () => {
      socket.current = null;
      current.current = null;
      ws.onmessage = ws.onopen = ws.onclose = null;
      ws.close();
    };
  }, [attempt, syncView, send]);
  return { view, send, canvas, surface, keyboard, retry, notice, setNotice };
}

function BrowserDialog({ dialog, send }) {
  const tr = useTranslation();
  const answer = useRef();
  function reply(accept) { send({ type: "dialog", accept, text: answer.current?.value || "" }); }
  return (
    <div className="hb-overlay">
      <form className="hb-dialog" role="dialog" aria-modal="true" aria-labelledby="hb-dialog-message"
        onKeyDown={event => { if (event.key === "Escape") reply(false); }}
        onSubmit={event => { event.preventDefault(); reply(true); }}>
        <p id="hb-dialog-message">{dialog.message}</p>
        {dialog.kind === "prompt" && <input ref={answer} defaultValue={dialog.default} autoFocus />}
        <div>
          {dialog.kind !== "alert" && <button type="button" onClick={() => reply(false)}>{tr("取消")}</button>}
          <button type="submit" className="primary" autoFocus={dialog.kind !== "prompt"}>{tr("确定")}</button>
        </div>
      </form>
    </div>
  );
}

export default function HostBrowser({ control, page, open, visible, sidebarButton, network, ip, busy, onNetwork, onClose, onStatus }) {
  const tr = useTranslation();
  const online = network.mode === "open";
  const { view, canvas, surface, keyboard, send, retry, notice, setNotice } = useBrowser(visible, online, control);
  const tabs = view.tabs || [];
  const active = tabs.find(item => item.id === view.active);
  const blank = active && !active.url && !active.failed;
  const address = useRef();
  const selectedButton = useRef();
  const [drafts, setDrafts] = useState({});
  const draft = drafts[active?.id] ?? null;
  const setDraft = value => setDrafts(previous => ({ ...previous, [active.id]: value }));
  // Keep edits on their tab when switching pages, but never across sessions.
  useEffect(() => {
    setDrafts(old => Object.fromEntries(tabs.filter(tab => old[tab.id] != null).map(tab => [tab.id, old[tab.id]])));
  }, [tabs.length]);
  const command = (type, tab = active?.id) => send({ type, tab });
  const networkPrompt = !online && (view.type === "state" || view.type === "error" && ["network", "disconnect"].includes(view.code));
  const newTab = tr("新标签页");
  const disabled = !online || !active;

  const blocked = Boolean(active?.dialog || view.upload);
  useLayoutEffect(() => {
    setNotice("");
    if (!visible || !active || blocked) return;
    selectedButton.current?.scrollIntoView({ block: "nearest", inline: "nearest" });
    if (blank || draft !== null) address.current?.focus({ preventScroll: true });
    else keyboard.current?.focus({ preventScroll: true });
  }, [active?.id, Boolean(blank), visible, blocked]);
  const closeTab = id => tabs.length === 1 && blank ? onClose() : command("close", id);
  useEffect(() => {
    if (!visible || blocked || !active) return;
    const handle = event => {
      if (event.detail === "newTab") command("new");
      else if (event.detail === "closeTab") closeTab(active.id);
      else return;
      event.preventDefault();
    };
    window.addEventListener("browser-tab-command", handle);
    return () => window.removeEventListener("browser-tab-command", handle);
  }, [visible, blocked, active?.id, tabs.length, Boolean(blank)]);
  function navigate(event) {
    event.preventDefault();
    if (!active || disabled) return;
    let url;
    try { url = normalizeURL(address.current.value); } catch { /* Report invalid addresses below. */ }
    if (!isValidSuggestionURL(url, { publicOnly: true })) { setNotice("address"); return; }
    setNotice("");
    setDraft(null);
    send({ type: "navigate", url, tab: active.id });
    keyboard.current?.focus({ preventScroll: true });
  }
  function shortcut(event) {
    if (!active || !primaryModifier(event) || active.dialog || view.upload || event.isComposing) return;
    const key = shortcutKey(event);
    if (key === "l") { address.current?.focus(); address.current?.select(); }
    else if (key === "t") command("new");
    else if (key === "w") closeTab(active.id);
    else if (key === "r") { if (!blank) command("reload"); }
    else if (key === "tab") {
      const index = tabs.indexOf(active) + (event.shiftKey ? -1 : 1);
      command("activate", tabs[(index + tabs.length) % tabs.length].id);
    } else return;
    event.preventDefault();
    event.stopPropagation();
  }
  const bar = <form className="hb-address" onSubmit={navigate}>
    {blank ? <Search size={18} /> : <Globe2 size={14} />}
    <input ref={address} aria-label={tr("地址栏")} value={draft ?? active?.url ?? ""}
      spellCheck={false} autoCapitalize="off" autoComplete="off" dir="auto"
      placeholder={tr("网页地址或搜索")} onChange={e => setDraft(e.target.value)}
      onFocus={e => e.target.select()}
      onKeyDown={e => { if (e.key === "Escape") { setDraft(null); if (!blank) keyboard.current?.focus(); } }} />
    {draft && <IconButton type="submit" icon={ArrowRight} label={tr("打开地址")} disabled={disabled} />}
  </form>;
  const connection = <button type="button" className="hb-connection" onClick={onNetwork}
    title={tr("网络与隔离检查")} aria-label={tr("网络与隔离检查")}>
    {online ? <ShieldCheck size={15} /> : <Globe2 size={15} />}<bdi>{online && network.healthy && ip ? ip : tr(network.label)}</bdi>
  </button>;
  const brand = <div className="hb-brand">
    {page.icon ? <img src={page.icon} width="44" height="44" alt="" /> : <Fingerprint size={42} />}
    Camoucat
  </div>;
  const start = view.type === "starting";
  const download = view.type === "download";
  const percent = download ? Math.floor(view.received * 100 / view.total) : 0;
  const intro = !active || blank || active.failed;
  const prompt = network.mode === "stopped" ? tr("启动环境后浏览网页") : tr(network.label);
  const networkAction = networkPrompt && <div className="hb-network" role="status">
    <span>{prompt}</span>
    <button onClick={onNetwork} disabled={busy}>{network.mode === "stopped" ? tr("启动环境") : tr("网络与隔离检查")}</button>
  </div>;
  return (
    <main className="host-browser" aria-label={page.title} hidden={!open} onKeyDownCapture={shortcut}>
      <header className="chrome hb-header">
        {sidebarButton}
        <div className="hb-tabs" role="tablist" aria-label={tr("浏览器标签页")}>
          {tabs.map(tab => <div className={"hb-tab" + (tab === active ? " active" : "")} key={tab.id}>
            <button type="button" role="tab" ref={tab === active ? selectedButton : null}
              aria-selected={tab === active} onClick={() => command("activate", tab.id)} title={tab.title || tab.url || newTab}>
              {tab.loading ? <LoaderCircle className="hb-spin" size={14} /> : tab.url ? <Globe2 size={14} /> : <Fingerprint size={15} />}
              <span>{tab.title || (tab.url ? new URL(tab.url).hostname : newTab)}</span>
            </button>
            <IconButton icon={X} label={tr("关闭标签")} onClick={() => closeTab(tab.id)} />
          </div>)}
        </div>
        {active && <IconButton icon={Plus} label={newTab} onClick={() => command("new")} />}
        <div className="hb-spacer" />
        <span className="hb-device"><Monitor size={14} />{tr("本机")}</span>
        {open && active && <BrowserDownloads sessionOnly ready onStatus={onStatus} downloads={view.downloads || []} />}
        <IconButton icon={Power} label={tr("关闭浏览器")} onClick={onClose} />
      </header>
      {active && !blank && <nav className="hb-toolbar" aria-label={tr("浏览器")}>
        <IconButton icon={ArrowLeft} label={tr("后退")} onClick={() => command("back")} />
        <IconButton icon={ArrowRight} label={tr("前进")} onClick={() => command("forward")} />
        <IconButton icon={RotateCw} label={tr("刷新")} onClick={() => command("reload")} />
        {bar}
        {connection}
      </nav>}
      <div className="hb-page" data-online={online}>
        <BrowserSurface {...{ control, canvas, surface, keyboard, send, onStatus }} tab={active} />
        {intro && <div className="hb-intro">
          {brand}
          {networkAction}
          {blank && online && <>
            {bar}
            <div className="hb-environment">
              {connection}
              <span><Clock3 size={15} /><bdi>{view.timezone}</bdi></span>
              <span><Languages size={15} /><bdi>{view.language}</bdi></span>
            </div>
          </>}
          {download && <div className="hb-download" role="status">
            <div><span>{tr("正在下载")} Camoucat</span><bdi>{percent}%</bdi></div>
            <progress value={view.received} max={view.total} />
            <small>{(view.received / 1048576).toFixed(1)} / {(view.total / 1048576).toFixed(1)} MiB</small>
          </div>}
          {start && <span className="hb-start" role="status"><LoaderCircle className="hb-spin" size={16} />{tr("正在启动服务…")}</span>}
          {!networkPrompt && (view.type === "error" || active?.failed) && <div className="hb-message" role="alert">
            <p>{view.code === "download" ? tr("浏览器下载或校验失败，请检查主机网络和可用空间。")
              : view.code === "profile" ? tr("无法打开本机浏览器资料，请检查原目录和访问权限。")
              : active?.failed ? tr("网页未能打开，请检查地址和网络。") : tr("浏览器连接暂时不可用")}</p>
            <button disabled={active?.loading} onClick={() => active?.failed ? command("reload") : retry()}>{tr("重试")}</button>
          </div>}
        </div>}
        {!intro && networkAction}
        {notice && <div className="hb-notice" role="alert">
          {notice === "address" ? tr("地址仅支持 http 或 https")
            : notice === "file" ? tr("无法添加文件，请选择普通文件后重试。")
            : notice === "size" ? tr("内容过长，请分段输入。") : tr("请先关闭部分标签页。")}
        </div>}
        {active?.dialog && <BrowserDialog dialog={active.dialog} send={send} />}
        {open && view.upload && <BrowserUploads requests={[{
          ...view.upload,
          respond: action => send({ type: "upload", id: view.upload.id, accept: action === "finish" }),
        }]} onStatus={onStatus} />}
      </div>
    </main>
  );
}
