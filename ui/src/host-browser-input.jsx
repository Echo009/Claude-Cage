import React, { useEffect, useImperativeHandle, useRef } from "react";
import { isMac, primaryModifier } from "./platform.mjs";
import { native, nativeAvailable, writeClipboard } from "./api";
import { useTranslation } from "./interface-language.mjs";

// This is a bitmap surface. The visited document never runs in the workbench,
// and a site cannot access the workbench's origin, clipboard or session.
export function BrowserSurface({ control, surface, canvas, keyboard, send, tab, onStatus }) {
  const tr = useTranslation();
  const composing = useRef(false);
  const move = useRef(null);
  const held = useRef(new Map());
  const active = Boolean(tab?.url && !tab.failed);
  const copy = useRef(null);
  const focused = () => active && document.activeElement === keyboard.current &&
    document.visibilityState === "visible" && document.hasFocus();

  // Native menus take precedence over WebView shortcuts on macOS. Leave Paste
  // with the focused textarea so both paths use the same user paste event.
  function edit(name) {
    if (!focused()) return false;
    if (name === "copy" || name === "cut") {
      const id = crypto.randomUUID();
      const revision = nativeAvailable() ? native("clipboardRevision").catch(() => undefined) : null;
      copy.current = { id, revision, cut: name === "cut", tab: tab.id };
      send({ type: "copy", id, tab: tab.id });
      return true;
    }
    if (!["undo", "redo", "selectAll"].includes(name)) return false;
    const keys = [isMac ? ["Meta", "MetaLeft", 91] : ["Control", "ControlLeft", 17]];
    if (name === "redo") keys.push(["Shift", "ShiftLeft", 16]);
    keys.push(name === "selectAll" ? ["a", "KeyA", 65] : ["z", "KeyZ", 90]);
    for (const type of ["keydown", "keyup"]) {
      for (const [key, code, keyCode] of type === "keydown" ? keys : keys.reverse()) {
        send({ type, key, code, keyCode, tab: tab.id });
      }
    }
    return true;
  }
  async function selection({ id, text }) {
    const request = copy.current;
    const valid = () => request && request === copy.current && request.id === id && request.tab === tab.id && focused();
    if (!valid() || !text) return;
    try {
      if (request.revision) {
        const revision = await request.revision;
        if (!valid()) return;
        if (typeof revision !== "number") throw new Error();
        const result = await native("clipboardSyncWrite", { text, revision });
        if (result?.superseded) throw new Error();
      } else await writeClipboard(text);
      if (valid() && request.cut) send({ type: "cut", tab: tab.id, id, text });
    } catch {
      if (valid()) onStatus(tr("复制未完成，请重新选择内容后重试。"));
    } finally {
      if (request === copy.current) copy.current = null;
    }
  }
  useImperativeHandle(control, () => ({ edit, selection }));

  const modifiers = e => (e.altKey ? 1 : 0) | (e.ctrlKey ? 2 : 0) | (e.shiftKey ? 4 : 0) | (e.metaKey ? 8 : 0);
  const point = e => {
    const rect = canvas.current.getBoundingClientRect();
    return {
      x: Math.round((e.clientX - rect.left) * canvas.current.width / rect.width),
      y: Math.round((e.clientY - rect.top) * canvas.current.height / rect.height),
      modifiers: modifiers(e),
    };
  };
  function pointer(event) {
    if (!active || !canvas.current.width) return;
    if (event.type === "mousedown") copy.current = null;
    const msg = {
      type: event.type, ...point(event),
      button: Math.max(0, event.button), buttons: event.buttons,
      clickCount: event.detail || 1, tab: tab.id,
    };
    if (move.current) cancelAnimationFrame(move.current);
    if (msg.type === "mousemove") {
      move.current = requestAnimationFrame(() => { send(msg); move.current = null; });
      return;
    }
    event.preventDefault();
    if (msg.type === "mousedown") {
      const field = keyboard.current;
      field.style.left = Math.min(event.nativeEvent.offsetX, canvas.current.clientWidth - 2) + "px";
      field.style.top = Math.min(event.nativeEvent.offsetY, canvas.current.clientHeight - 2) + "px";
      field.focus({ preventScroll: true });
    }
    send(msg);
  }
  useEffect(() => {
    const el = canvas.current;
    if (!active || !el) return;
    function wheel(e) {
      e.preventDefault();
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? el.clientHeight : 1;
      send({ type: "wheel", ...point(e), deltaX: e.deltaX * unit, deltaY: e.deltaY * unit, tab: tab.id });
    }
    el.addEventListener("wheel", wheel, { passive: false });
    return () => {
      if (move.current) cancelAnimationFrame(move.current);
      el.removeEventListener("wheel", wheel);
    };
  }, [active, tab?.id, send]);
  function key(e) {
    if (e.defaultPrevented || composing.current || e.nativeEvent.isComposing || e.keyCode === 229) return;
    // Only a user paste supplies clipboard content. Never poll the clipboard.
    if (primaryModifier(e) && e.code === "KeyV") return;
    e.preventDefault();
    if (e.type === "keydown" && primaryModifier(e) && ["KeyC", "KeyX"].includes(e.code)) {
      edit(e.code === "KeyC" ? "copy" : "cut");
      return;
    }
    if (e.type === "keydown") copy.current = null;
    const msg = { type: e.type, key: e.key, code: e.code, keyCode: e.keyCode, location: e.location, repeat: e.repeat, tab: tab.id };
    if (e.type === "keydown") {
      held.current.set(e.code, msg);
      if (e.key.length === 1 && !e.metaKey && !e.ctrlKey && !e.altKey) msg.text = e.key;
    } else if (!held.current.delete(e.code)) return;
    send(msg);
  }
  function release() {
    copy.current = null;
    for (const msg of held.current.values()) send({ ...msg, type: "keyup", text: "", repeat: false });
    held.current.clear();
  }
  return (
    <div className="hb-surface" ref={surface}>
      <canvas ref={canvas} hidden={!active} aria-hidden="true"
        onPointerDown={e => e.currentTarget.setPointerCapture(e.pointerId)}
        onMouseDown={pointer} onMouseMove={pointer} onMouseUp={pointer}
        onContextMenu={e => e.preventDefault()} />
      <textarea ref={keyboard} className="hb-keyboard" autoComplete="off" autoCapitalize="off" spellCheck={false}
        aria-label={tr("操作浏览器")} disabled={!active}
        onKeyDown={key} onKeyUp={key} onBlur={release}
        onCompositionStart={() => { composing.current = true; }}
        onCompositionEnd={e => {
          composing.current = false;
          if (e.data) send({ type: "text", text: e.data, tab: tab.id });
          e.currentTarget.value = "";
        }}
        onInput={e => {
          if (composing.current || e.nativeEvent.isComposing) return;
          e.currentTarget.value = "";
        }}
        onPaste={e => {
          e.preventDefault();
          const text = e.clipboardData.getData("text/plain");
          if (text) send({ type: "text", text, tab: tab.id });
        }} />
    </div>
  );
}
