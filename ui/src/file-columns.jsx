import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import { ChevronDown, ChevronUp } from "lucide-react";
import { clampWidth, columnSettings, defaultWidths, dragColumns, maxWidth, minWidth, moveColumn } from "./file-columns.mjs";
import { useTranslation } from "./interface-language.mjs";

const storageKey = "cage-file-columns";
const actionsWidth = 42;

export function useFileColumns() {
  const [columns, update] = useState(() => {
    try { return columnSettings(JSON.parse(localStorage.getItem(storageKey))); }
    catch { return columnSettings(); }
  });
  useEffect(() => {
    try { localStorage.setItem(storageKey, JSON.stringify(columns)); }
    catch { /* The table still works without persistent preferences. */ }
  }, [columns]);
  return [columns, update];
}

function fitWidth(table, key) {
  const context = document.createElement("canvas").getContext("2d");
  let width = minWidth(key);
  for (const cell of table.querySelectorAll('[data-column="' + key + '"]')) {
    const label = cell.querySelector("bdi, code, span");
    if (!label) continue;
    // Measure intrinsic text, unaffected by a stretched cell or ellipsis.
    const style = getComputedStyle(label);
    context.font = [style.fontWeight, style.fontSize, style.fontFamily].join(" ");
    const icons = cell.tagName === "TH" ? 20 : [...cell.querySelectorAll("svg")].reduce(
      (sum, icon) => sum + icon.getBoundingClientRect().width + 8, 0);
    width = Math.max(width, context.measureText(label.textContent).width + icons + 32);
  }
  return clampWidth(key, width);
}

export function FileTable({ columns, update, onSort, disabled, children }) {
  const tr = useTranslation();
  const labels = { name: tr("名称"), size: tr("大小"), path: tr("客机路径"), host_path: tr("本机路径"), modified: tr("修改时间") };
  const table = useRef(null);
  const gesture = useRef(null);
  const suppressClick = useRef(false);
  const [available, setAvailable] = useState(0);
  const [resize, setResize] = useState(null);
  const { order, sort, desc } = columns;
  const widths = { ...defaultWidths, ...columns.widths };
  const total = () => order.reduce((sum, key) => sum + widths[key], actionsWidth);
  const flexible = ["path", "host_path"].filter(key => !columns.widths[key] && key !== resize?.key);
  if (resize) widths[resize.key] = resize.width;
  if (!flexible.length && !columns.widths.name && resize?.key !== "name") flexible.push("name");
  const extra = flexible.length ? Math.max(0, available - total()) / flexible.length : 0;
  for (const key of flexible) widths[key] += extra;

  useLayoutEffect(() => {
    const view = table.current.parentElement;
    const observer = new ResizeObserver(() => setAvailable(view.clientWidth));
    observer.observe(view);
    return () => observer.disconnect();
  }, []);
  useEffect(() => {
    const cancel = () => gesture.current?.end(false);
    const escape = event => {
      if (event.key === "Escape" && gesture.current) {
        event.preventDefault();
        event.stopPropagation();
        cancel();
      }
    };
    window.addEventListener("blur", cancel);
    window.addEventListener("keydown", escape, true);
    return () => {
      window.removeEventListener("blur", cancel);
      window.removeEventListener("keydown", escape, true);
      cancel();
    };
  }, [columns, disabled]);

  const setWidth = (key, width) => update({ ...columns, widths: { ...columns.widths, [key]: clampWidth(key, width) } });
  const move = (from, to) => update({ ...columns, order: moveColumn(order, from, to) });
  const start = (event, key, sizing) => {
    if (disabled || event.button !== 0 || !event.isPrimary || gesture.current) return;
    const handle = event.currentTarget;
    const node = table.current;
    const view = node.parentElement;
    const sign = getComputedStyle(node).direction === "rtl" ? -1 : 1;
    const from = order.indexOf(key);
    const startX = event.clientX;
    const scroll = view.scrollLeft;
    const id = event.pointerId;
    handle.setPointerCapture(id);
    suppressClick.current = false;
    let target = from, width = widths[key], offset = 0, frame = 0;
    let x = startX;
    const track = () => {
      const dx = (x - startX + view.scrollLeft - scroll) * sign;
      if (sizing) {
        width = clampWidth(key, widths[key] + dx);
        setResize({ key, width });
        return;
      }
      if (!suppressClick.current && Math.abs(dx) < 4) return;
      suppressClick.current = true;
      node.dataset.dragging = key;
      const drag = dragColumns(order, widths, from, dx);
      target = drag.target;
      offset = drag.offset * sign;
      for (const column of order) node.style.setProperty("--move-" + column, (drag.shifts[column] || 0) * sign + "px");
      const rect = view.getBoundingClientRect();
      const speed = Math.min(16, Math.max(0, x - rect.right + 24)) - Math.min(16, Math.max(0, rect.left + 24 - x));
      if (speed) {
        const before = view.scrollLeft;
        view.scrollLeft += speed;
        if (before !== view.scrollLeft) frame = requestAnimationFrame(track);
      }
    };
    gesture.current = {
      id,
      move(pointer) {
        x = pointer.clientX;
        cancelAnimationFrame(frame);
        track();
      },
      end(commit) {
        gesture.current = null;
        cancelAnimationFrame(frame);
        if (handle.hasPointerCapture(id)) handle.releasePointerCapture(id);
        if (sizing) {
          setResize(null);
          if (commit && width !== widths[key]) setWidth(key, width);
          return;
        }
        if (!suppressClick.current) return;
        delete node.dataset.dragging;
        for (const column of order) node.style.removeProperty("--move-" + column);
        if (!commit) return;
        if (target !== from) move(from, target);
        if (offset && !matchMedia("(prefers-reduced-motion: reduce)").matches) {
          for (const cell of node.querySelectorAll('[data-column="' + key + '"]')) {
            cell.animate([{ transform: "translateX(" + offset + "px)" }, { transform: "translateX(0)" }],
              { duration: 145, easing: "cubic-bezier(.22,.75,.3,1)" });
          }
        }
      },
    };
  };
  const events = (key, sizing) => ({
    onPointerDown: event => start(event, key, sizing),
    onPointerMove: event => { if (gesture.current?.id === event.pointerId) gesture.current.move(event); },
    onPointerUp: event => { if (gesture.current?.id === event.pointerId) gesture.current.end(true); },
    onLostPointerCapture: event => { if (gesture.current?.id === event.pointerId) gesture.current.end(false); },
    onPointerCancel: event => { if (gesture.current?.id === event.pointerId) gesture.current.end(false); },
    onKeyDown: event => {
      if (disabled || !["ArrowLeft", "ArrowRight"].includes(event.key) || (!sizing && !event.altKey)) return;
      event.preventDefault();
      event.stopPropagation();
      const step = (event.key === "ArrowRight" ? 1 : -1) * (getComputedStyle(table.current).direction === "rtl" ? -1 : 1);
      if (sizing) setWidth(key, widths[key] + step * 16);
      else move(order.indexOf(key), order.indexOf(key) + step);
    },
  });
  return <table ref={table} className="directory-table" style={{ width: total() }}>
    <colgroup>
      {order.map(key => <col key={key} style={{ width: widths[key] }} />)}
      <col style={{ width: actionsWidth }} />
    </colgroup>
    <thead onContextMenu={event => { event.preventDefault(); event.stopPropagation(); }}><tr>
      {order.map(key => <th key={key} data-column={key} scope="col"
        aria-sort={sort === key ? (desc ? "descending" : "ascending") : undefined}>
        <button type="button" disabled={disabled} aria-keyshortcuts="Alt+ArrowLeft Alt+ArrowRight"
          {...events(key, false)} onClick={event => {
            if (event.detail && suppressClick.current) return;
            onSort(key);
          }}>
          <span>{labels[key]}</span>
          {sort === key && (desc ? <ChevronDown size={13} /> : <ChevronUp size={13} />)}
        </button>
        <div role="separator" aria-label={labels[key]} aria-orientation="vertical" tabIndex={disabled ? -1 : 0}
          aria-valuemin={minWidth(key)} aria-valuemax={maxWidth} aria-valuenow={Math.round(widths[key])}
          className="directory-resize" {...events(key, true)}
          onDoubleClick={() => { if (!disabled) setWidth(key, fitWidth(table.current, key)); }} />
      </th>)}
      <th scope="col" aria-label={tr("操作")} />
    </tr></thead>
    {children}
  </table>;
}
