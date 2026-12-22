import React, { useEffect, useImperativeHandle, useRef, useState } from "react";
import {
  ArrowUp, Check, ChevronLeft, ChevronRight, ClipboardPaste, Copy, File, FileCode2, FileImage,
  FileText, Folder, FolderOpen, FolderPlus, FolderSearch, HardDrive, Link2, MoreHorizontal,
  Pencil, RefreshCw, Search, SquareTerminal, X,
} from "lucide-react";
import { api, writeClipboard, writeLocalPath } from "./api";
import { menuAnchor } from "./anchored-menu.mjs";
import { assertConnection, getClientContext, isRemoteClient } from "./client-context.mjs";
import { FileTable, useFileColumns } from "./file-columns.jsx";
import { directoryRequests } from "./file-directory-requests.mjs";
import { breadcrumbs, canCopyItem, directoryRoot, fileShortcut, isFolder, selectFiles, shellPath } from "./file-directory-state.mjs";
import { formatFileSize } from "./file-size.mjs";
import { InlineSelect } from "./inline-select";
import { useInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { isMac, shortcut } from "./platform.mjs";
import { SidebarActionMenu } from "./sidebar-action-menu";
import { projectName } from "./workspace-state.mjs";
import "./file-directory.css";

function fileIcon(item) {
  if (item.kind === "link") return Link2;
  if (isFolder(item)) return Folder;
  if (/\.(jpe?g|gif|png|webp|avif|svg|heic)$/i.test(item.name)) return FileImage;
  if (/\.(py|go|tsx?|jsx?|mjs|css|html|json|sh|rs|java|cpp|c|h)$/i.test(item.name)) return FileCode2;
  if (/\.(md|txt|pdf|rtf|docx?|csv|log)$/i.test(item.name)) return FileText;
  return File;
}

function Tool({ icon: Icon, label, ...props }) {
  return <button type="button" className="icon-button" title={label} aria-label={label} {...props}>
    <Icon size={16} aria-hidden="true" />
  </button>;
}

function FileNameEditor({ item, disabled, onSave, onCancel }) {
  const tr = useTranslation();
  const input = useRef(null);
  useEffect(() => {
    const field = input.current;
    field.focus();
    const dot = field.value.lastIndexOf(".");
    field.setSelectionRange(0, item?.kind === "file" && dot > 0 ? dot : field.value.length);
  }, [item]);
  return <form className="directory-editor" onSubmit={event => {
    event.preventDefault();
    onSave(input.current.value);
  }} onKeyDown={event => {
    if (!event.nativeEvent.isComposing && event.key === "Escape") {
      event.stopPropagation(); onCancel();
    }
  }}>
    <input ref={input} dir="auto" aria-label={item ? tr("重命名") : tr("新建文件夹")}
      defaultValue={item?.name || tr("新建文件夹")} disabled={disabled} required autoComplete="off" />
    <button type="submit" className="icon-button" aria-label={tr("保存")} disabled={disabled}><Check size={15} /></button>
    <Tool icon={X} label={tr("取消")} onClick={onCancel} disabled={disabled} />
  </form>;
}

function PathButton({ item, host = false, copied, onCopy, disabled }) {
  const tr = useTranslation();
  const path = host ? item.host_path : item.path;
  const label = host ? tr("复制本机路径") : item.raw ? tr("复制为终端参数") : tr("复制客机路径");
  const done = copied?.id === item.id && copied.host === host;
  if (!path) return <span className="directory-unmapped">—</span>;
  const split = Math.max(path.lastIndexOf("/"), host ? path.lastIndexOf("\\") : -1) + 1;
  return <button type="button" className="directory-path" title={path} disabled={disabled}
    aria-label={label + " " + path} data-copied={done || undefined}
    draggable={false} onClick={event => { event.stopPropagation(); onCopy(item, host); }}>
    <code dir="ltr"><span>{path.slice(0, split)}</span><span>{path.slice(split)}</span></code>
    {done ? <Check size={14} /> : <Copy size={13} />}
  </button>;
}

function DirectoryMenu({ menu, directory, readonly, count, canCopy, canEdit, canPaste, onClose, onOpen, onEdit, onCopy,
  onPaste, onPath, onReveal, onRefresh }) {
  const tr = useTranslation();
  const { item } = menu;
  const target = item || directory;
  const folder = isFolder(item) && count === 1;
  return <SidebarActionMenu id="directory-actions" menu={menu} label={tr("{0} 的操作", target.name)} onClose={onClose}>
    {folder && <button type="button" role="menuitem" onClick={() => onOpen(item.id)}>
      <FolderOpen size={15} />{tr("打开文件夹")}
    </button>}
    {count <= 1 && target.host_path && <button type="button" role="menuitem" onClick={() => onReveal(target)}>
      <FolderSearch size={15} />{isMac ? tr("在 Finder 中显示") : tr("在文件夹中显示")}
    </button>}
    {item && <button type="button" role="menuitem" disabled={!canCopy}
      onClick={onCopy}><Copy size={15} />{count > 1 ? tr("复制 {0} 项", count) : tr("复制")}<kbd>{shortcut("⌘C")}</kbd></button>}
    <button type="button" role="menuitem" disabled={!canPaste(folder ? item : directory)} onClick={() => onPaste(folder ? item : directory)}>
      <ClipboardPaste size={15} />{folder ? tr("粘贴到此文件夹") : tr("粘贴")}<kbd>{shortcut("⌘V")}</kbd>
    </button>
    {count <= 1 && <>
    <div role="separator" className="menu-separator" />
    {!target.raw && <button type="button" role="menuitem" onClick={() => onPath(target, false)}>
      <Copy size={15} />{tr("复制客机路径")}
    </button>}
    <button type="button" role="menuitem" onClick={() => onPath(target, false, true)}>
      <SquareTerminal size={15} />{tr("复制为终端参数")}
    </button>
    {target.host_path && <button type="button" role="menuitem" onClick={() => onPath(target, true)}>
      <HardDrive size={15} />{tr("复制本机路径")}
    </button>}
    <div role="separator" className="menu-separator" />
    {item && <button type="button" role="menuitem" disabled={!canEdit(item)}
      onClick={() => onEdit(item)}><Pencil size={15} />{tr("重命名")}<kbd>{isMac ? "↵" : "F2"}</kbd></button>}
    </>}
    <button type="button" role="menuitem" disabled={readonly} onClick={() => onEdit(null)}>
      <FolderPlus size={15} />{tr("新建文件夹")}
    </button>
    <button type="button" role="menuitem" onClick={onRefresh}><RefreshCw size={15} />{tr("刷新")}</button>
  </SidebarActionMenu>;
}

export default function FileDirectory({ ready, ...props }) {
  const tr = useTranslation();
  return ready ? <DirectoryBrowser key={JSON.stringify(props.projects.map(group => group.folders))} {...props} /> : <p className="directory-state">{tr("请先启动环境")}</p>;
}

function DirectoryBrowser({ ref, projects, workspace, cached, onStatus }) {
  const tr = useTranslation();
  const { active } = useInterfaceLanguage();
  const date = new Intl.DateTimeFormat(active, { dateStyle: "short", timeStyle: "short" });
  const [columns, setColumns] = useFileColumns();
  const { sort, desc } = columns;
  const [listing, setListing] = useState(null);
  const [request, setRequest] = useState({});
  const [history, setHistory] = useState({ back: [], forward: [] });
  const [query, setQuery] = useState("");
  const [selection, setSelection] = useState(() => selectFiles([], {}, ""));
  const [clipboard, setClipboard] = useState(null);
  const [copied, setCopied] = useState(null);
  const [menu, setMenu] = useState(null);
  const [editing, setEditing] = useState(null);
  const [reading, setReading] = useState(true);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const viewport = useRef(null);
  const operation = useRef(null);
  const directory = listing?.directory;
  const entries = listing?.entries || [];
  const selected = entries.filter(item => selection.ids.has(item.id));
  const chosen = selected.length === 1 ? selected[0] : null;
  const root = listing && directoryRoot(listing);
  const remote = isRemoteClient();
  const connection = getClientContext().connection_id;
  const busy = working || reading;
  const readonly = listing?.readonly;
  const canCopy = selected.length > 0 && selected.every(item => canCopyItem(item, remote));
  const canEdit = item => !readonly && (!item || (canCopyItem(item, remote) && !item.no_rename && item.mount !== item.path && !item.host_readonly));
  const canPaste = item => !editing && clipboard && !readonly && canCopyItem(item, remote) && !item.host_readonly;
  const select = (id = "", event) => setSelection(selectFiles(entries, selection, id, event));

  useEffect(() => () => operation.current?.abort(), []);
  useEffect(() => {
    // A WebView Select All can start outside this panel. Keep the browser
    // from serializing the table as text or HTML through a body-level copy.
    const preventExport = event => {
      if (event.target.closest?.(".file-directory, input, textarea") || window.getSelection()?.isCollapsed) return;
      if (viewport.current && window.getSelection()?.containsNode(viewport.current, true)) event.preventDefault();
    };
    document.addEventListener("copy", preventExport, true);
    document.addEventListener("cut", preventExport, true);
    return () => {
      document.removeEventListener("copy", preventExport, true);
      document.removeEventListener("cut", preventExport, true);
    };
  }, []);
  useEffect(() => {
    if (!copied) return;
    const timer = setTimeout(() => setCopied(null), 1800);
    return () => clearTimeout(timer);
  }, [copied]);
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    const load = async () => {
      const post = (path, body) => {
        signal.throwIfAborted();
        assertConnection(connection);
        return api(path, body, "POST", {}, { signal });
      };
      if (request.refresh && cached) await post("/projects/refresh", {});
      const next = await directoryRequests(post, remote).list({
        directory: request.directory, cursor: request.cursor, query, sort, desc,
        workspace: request.directory ? undefined : workspace,
      });
      if (signal.aborted) return;
      setListing(previous => {
        if (!request.cursor || previous?.directory.id !== next.directory.id) return next;
        const seen = new Set(previous.entries.map(item => item.id));
        return { ...next, entries: previous.entries.concat(next.entries.filter(item => !seen.has(item.id))) };
      });
      if (!request.cursor) {
        setSelection(selectFiles(next.entries, {}, request.select || ""));
        if (viewport.current) viewport.current.scrollTop = 0;
      }
    };
    setReading(true);
    setError("");
    const timer = setTimeout(() => {
      load().catch(failure => {
        if (signal.aborted) return;
        setError(failure.message);
        setSelection(selectFiles([], {}, ""));
        setClipboard(null);
        if (!request.cursor) setListing(null);
      }).finally(() => { if (!signal.aborted) setReading(false); });
    }, request.search ? 180 : 0);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [request, workspace, query, cached, remote, connection, sort, desc]);

  const navigate = (id, direction) => {
    if (working || !id) return;
    const current = directory?.id || request.directory;
    if (current && current !== id) {
      setHistory(({ back, forward }) => direction === "back" ?
        { back: back.slice(0, -1), forward: [...forward, current] } :
        { back: [...back, current], forward: direction === "forward" ? forward.slice(0, -1) : [] });
    }
    setQuery(""); setEditing(null); select(); setMenu(null);
    setRequest({ directory: id });
    viewport.current?.focus();
  };
  const refresh = () => {
    setEditing(null);
    setRequest({ directory: directory?.id || request.directory, refresh: true, select: chosen?.id });
  };
  const sortBy = key => {
    setColumns({ ...columns, sort: key, desc: key === sort && !desc });
    setRequest({ directory: directory.id, select: chosen?.id });
  };
  const rootLabel = item => {
    if (item.kind === "home") return tr("用户目录");
    if (item.kind === "system") return tr("系统根目录");
    if (item.kind === "downloads") return tr("下载暂存");
    return projectName(item.path, projects);
  };

  const perform = async action => {
    if (operation.current || busy) return;
    const controller = new AbortController();
    operation.current = controller;
    const { signal } = controller;
    const current = () => {
      signal.throwIfAborted();
      assertConnection(connection);
    };
    const service = directoryRequests((path, body) => {
      current();
      return api(path, body, "POST", {}, { signal });
    }, remote);
    setWorking(true);
    try {
      current();
      await action(service, current);
    } catch (failure) {
      if (!signal.aborted) onStatus(tr(failure.message), "error");
    } finally {
      operation.current = null;
      if (!signal.aborted) setWorking(false);
    }
  };
  const copyPath = (item, host, terminal = false) => perform(async (service, current) => {
    if (host) {
      const path = await service.host(item, "check");
      current();
      if (!document.hasFocus()) return;
      await writeLocalPath(path);
    } else {
      await writeClipboard(terminal || item.raw ? shellPath(item) : item.path);
    }
    current();
    setCopied({ id: item.id, host });
    setClipboard(null);
    onStatus(host ? tr("已复制本机路径，仅限本机粘贴") : tr("已复制"));
    viewport.current?.focus();
  });
  const reveal = item => perform(service => service.host(item, "reveal"));
  const startEdit = item => {
    if (!canEdit(item) || busy) return;
    setEditing({ item });
    if (!item) viewport.current.scrollTop = 0;
  };
  const cancelEdit = () => { setEditing(null); viewport.current?.focus(); };
  const reload = id => {
    setEditing(null);
    setQuery("");
    setRequest({ directory: directory.id, select: id });
    viewport.current?.focus();
  };
  const save = name => {
    const item = editing.item;
    if (item && name === item.name) { cancelEdit(); return; }
    void perform(async (service, current) => {
      const result = await service.save(directory, item, name);
      current();
      if (item && clipboard?.some(source => source.id === item.id)) setClipboard(null);
      reload(result.created);
      onStatus(tr("已保存"));
    });
  };
  const copy = () => {
    if (!canCopy || busy) return;
    setClipboard(selected);
    onStatus(selected.length > 1 ? tr("已复制 {0} 项", selected.length) : tr("已复制") + " · " + chosen.name);
    viewport.current?.focus();
  };
  const paste = target => {
    if (!canPaste(target)) return;
    void perform(async (service, current) => {
      let done = 0;
      let created;
      try {
        for (const item of clipboard) {
          current();
          const result = await service.copy(item, target);
          current();
          created = result.created;
          done++;
        }
        onStatus(tr("已粘贴"));
      } catch (failure) {
        current();
        // Do not silently replay the completed items on retry.
        setClipboard(null);
        onStatus((done ? tr("已粘贴 {0} 项", done) + " · " : "") + tr(failure.message), "error");
      }
      reload(target.id === directory.id ? created : target.id);
    });
  };

  const selectAll = () => setSelection({
    ids: new Set(entries.map(item => item.id)), focus: entries.at(-1)?.id, anchor: entries[0]?.id,
  });
  const edit = command => {
    if (!["copy", "paste", "selectAll"].includes(command)) return false;
    const activeField = document.activeElement;
    if (activeField?.matches("input, textarea, [contenteditable=true]")) return false;
    if (!busy && !editing && directory && document.hasFocus()) {
      if (menu) setMenu(null);
      if (command === "copy") copy();
      else if (command === "selectAll") selectAll();
      else paste(isFolder(menu?.item) && chosen ? chosen : directory);
    }
    return true;
  };
  useImperativeHandle(ref, () => ({ edit }));
  const handleClipboard = event => {
    if (event.target.matches("input")) {
      if (event.type !== "paste") setClipboard(null);
      return;
    }
    event.preventDefault();
    if (event.type !== "cut") edit(event.type);
  };
  const openMenu = (event, item, anchor = event.currentTarget) => {
    event.preventDefault(); event.stopPropagation();
    if (busy || editing) return;
    if (!item || !selection.ids.has(item.id)) select(item?.id);
    setMenu({ ...menuAnchor(event, anchor), item });
  };
  const keydown = event => {
    if (event.nativeEvent.isComposing || editing || menu || !directory) return;
    const command = fileShortcut(event);
    if (command && edit(command)) { event.preventDefault(); return; }
    if (busy || event.target.closest("button, input, [role=separator]")) return;
    const index = entries.findIndex(item => item.id === selection.focus);
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "a") {
      selectAll();
    } else if ((event.key === "Backspace" || event.metaKey && event.key === "ArrowUp") && listing.parent) navigate(listing.parent);
    else if ((event.key === "F2" || isMac && event.key === "Enter") && chosen) startEdit(chosen);
    else if ((event.key === "Enter" || event.metaKey && event.key === "ArrowDown") && isFolder(chosen)) navigate(chosen.id);
    else if (event.key === "ContextMenu" || event.key === "F10" && event.shiftKey) {
      const row = viewport.current.querySelector('[aria-selected="true"]');
      openMenu(event, selected[0], row || viewport.current);
    } else if ((event.key === "ArrowUp" || event.key === "ArrowDown") && entries.length) {
      const next = Math.max(0, Math.min(entries.length - 1, index + (event.key === "ArrowDown" ? 1 : -1)));
      select(entries[next].id, event);
      viewport.current.querySelectorAll("tbody tr")[next]?.scrollIntoView({ block: "nearest" });
    } else if (event.key === "Escape") select();
    else return;
    event.preventDefault();
  };

  const pathProps = { copied, onCopy: copyPath, disabled: busy || Boolean(editing) };
  const editor = <FileNameEditor item={editing?.item} disabled={working} onSave={save} onCancel={cancelEdit} />;
  return <div className="file-directory"
    onCopyCapture={handleClipboard} onCutCapture={handleClipboard} onPasteCapture={handleClipboard}
    onKeyDownCapture={event => {
      if (!menu) return;
      const command = fileShortcut(event);
      if (command && edit(command)) event.preventDefault();
    }}
    onDragStart={event => event.preventDefault()} onDrop={event => event.preventDefault()}>
    <div className="directory-toolbar">
      <div className="directory-nav">
        <Tool icon={ChevronLeft} label={tr("后退")} disabled={busy || !history.back.length} onClick={() => navigate(history.back.at(-1), "back")} />
        <Tool icon={ChevronRight} label={tr("前进")} disabled={busy || !history.forward.length} onClick={() => navigate(history.forward.at(-1), "forward")} />
        <Tool icon={ArrowUp} label={tr("返回上级文件夹")} disabled={busy || !listing?.parent} onClick={() => navigate(listing.parent)} />
      </div>
      {directory && <div className="directory-location">
        <InlineSelect value={root.id} aria-label={tr("文件目录")} onValueChange={id => navigate(id)} disabled={working}>
          {listing.roots.map(item => <option key={item.id} value={item.id}>{rootLabel(item)}</option>)}
        </InlineSelect>
        <div className="directory-crumbs" dir="ltr">
          {breadcrumbs(directory, root).map(crumb => <React.Fragment key={crumb.id}>
            <ChevronRight size={13} aria-hidden="true" />
            <button type="button" dir="auto" title={crumb.name} onClick={() => navigate(crumb.id)}>{crumb.name}</button>
          </React.Fragment>)}
        </div>
        {readonly && <span className="directory-readonly">{tr("只读")}</span>}
      </div>}
      <label className="directory-search">
        <Search size={14} />
        <input type="search" value={query} disabled={!directory || working} placeholder={tr("搜索")} aria-label={tr("搜索")}
          onChange={event => {
            setQuery(event.target.value); setRequest({ directory: directory.id, search: true }); setEditing(null);
          }} />
      </label>
      <div className="directory-tools">
        <Tool icon={FolderPlus} label={tr("新建文件夹")} disabled={busy || editing || !directory || readonly} onClick={() => startEdit(null)} />
        <Tool icon={ClipboardPaste} label={tr("粘贴")} disabled={busy || !canPaste(directory)} onClick={() => paste(directory)} />
        <Tool icon={RefreshCw} label={tr("刷新")} disabled={busy} onClick={refresh} />
      </div>
    </div>
    <div className="directory-viewport" ref={viewport} tabIndex={0} aria-label={tr("文件目录")}
      aria-busy={busy} onKeyDown={keydown} onContextMenu={event => { if (directory && !event.target.closest("input")) openMenu(event, null); }}
      onClick={event => { if (event.target === event.currentTarget) select(); }}>
      {directory && <FileTable columns={columns} update={setColumns} onSort={sortBy} disabled={busy || Boolean(editing)}>
        <tbody>
          {editing && !editing.item && <tr className="directory-edit-row"><td colSpan={6}>{editor}</td></tr>}
          {entries.map(item => {
            const Icon = fileIcon(item);
            const folder = isFolder(item);
            const editingRow = editing?.item?.id === item.id;
            const cells = {
              name: <div className="directory-name">
                <Icon size={17} aria-hidden="true" className={folder ? "directory-folder" : ""} />
                <bdi title={item.name}>{item.name}</bdi>
                {folder && <button type="button" className="directory-enter" aria-label={tr("打开 {0}", item.name)}
                  onClick={event => { event.stopPropagation(); navigate(item.id); }}><ChevronRight size={15} /></button>}
              </div>,
              size: <span>{item.size == null ? "—" : formatFileSize(item.size, active)}</span>,
              path: <PathButton item={item} {...pathProps} />,
              host_path: <PathButton item={item} host {...pathProps} />,
              modified: <span>{item.modified != null && Number.isFinite(new Date(item.modified).getTime()) ? date.format(item.modified) : "—"}</span>,
            };
            return <tr key={item.id} tabIndex={-1} aria-selected={selection.ids.has(item.id)} data-editing={editingRow || undefined}
              onContextMenu={event => { if (!editingRow) openMenu(event, item); }}
              onClick={event => {
                if (editing || busy || event.target.closest("button")) return;
                select(item.id, event);
                viewport.current.focus();
              }}
              onDoubleClick={event => {
                if (folder && !editing && !busy && !event.target.closest("button, input")) navigate(item.id);
              }}>
              {editingRow ? <td colSpan={6}>{editor}</td> : <>
                {columns.order.map(key => <td key={key} data-column={key}>{cells[key]}</td>)}
                <td className="directory-menu"><Tool icon={MoreHorizontal} label={tr("{0} 的操作", item.name)}
                  onClick={event => openMenu(event, item)} /></td>
              </>}
            </tr>;
          })}
        </tbody>
      </FileTable>}
      {error ? <div className="directory-state" role="alert">{error}
        <button type="button" onClick={() => setRequest({ ...request })}>{tr("重试")}</button></div> :
        reading ? <div className="directory-state" role="status">{tr("正在读取…")}</div> :
        !entries.length && !editing && <div className="directory-state">{query ? tr("没有匹配的文件") : tr("文件夹为空")}</div>}
      {listing?.cursor && !reading && !error && <button className="directory-more" type="button"
        onClick={() => setRequest({ directory: directory.id, cursor: listing.cursor })}>{tr("加载更多")}</button>}
    </div>
    {directory && <div className="directory-footer">
      <FolderOpen size={15} aria-hidden="true" />
      <PathButton item={directory} {...pathProps} />
      <span className="directory-total" aria-live="polite">{selected.length ? tr("已选择 {0} 项", selected.length) : tr("{0} 项", entries.length + (listing.cursor ? "+" : ""))}</span>
      {working && <span role="status">{tr("正在处理…")}</span>}
      <Tool icon={MoreHorizontal} label={tr("{0} 的操作", directory.name)} onClick={event => openMenu(event, null)} />
    </div>}
    {menu && <DirectoryMenu menu={menu} directory={directory} readonly={readonly}
      count={selected.length} canCopy={canCopy} canEdit={canEdit} canPaste={canPaste}
      onClose={() => setMenu(null)} onOpen={navigate} onEdit={startEdit} onCopy={copy} onPaste={paste}
      onPath={copyPath} onReveal={reveal} onRefresh={refresh} />}
  </div>;
}
