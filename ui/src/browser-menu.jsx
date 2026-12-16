import React, { useEffect, useRef, useState } from "react";
import { MoreHorizontal } from "lucide-react";
import { useTranslation } from "./interface-language.mjs";

export function BrowserMenu({ id, triggerRef, onToggle, trailing, children }) {
  const tr = useTranslation();
  const [toolsOpen, setToolsOpen] = useState(false);
  const localTrigger = useRef(), toolsMenu = useRef();
  const toolsTrigger = triggerRef ?? localTrigger;
  useEffect(() => { setToolsOpen(false); }, [id]);
  useEffect(() => {
    if (!toolsOpen) return;
    const menu = toolsMenu.current;
    (menu.querySelector('[role="menuitem"]:not(:disabled)') ?? menu).focus();
    const dismiss = event => {
      if (!toolsMenu.current?.contains(event.target) && !toolsTrigger.current?.contains(event.target)) setToolsOpen(false);
    };
    document.addEventListener("pointerdown", dismiss);
    return () => document.removeEventListener("pointerdown", dismiss);
  }, [toolsOpen, toolsTrigger]);
  const menuKey = event => {
    if (event.key === "Tab") {
      setTimeout(() => {
        if (!toolsMenu.current?.contains(document.activeElement) && document.activeElement !== toolsTrigger.current) setToolsOpen(false);
      }, 0);
      return;
    }
    if (event.key === "Escape") {
      event.preventDefault(); event.stopPropagation(); setToolsOpen(false); toolsTrigger.current?.focus();
      return;
    }
    if (event.target.getAttribute("role") !== "menuitem") return;
    const items = [...toolsMenu.current.querySelectorAll('[role="menuitem"]:not(:disabled)')];
    if (!items.length) return;
    const index = items.indexOf(event.target);
    const next = event.key === "ArrowDown" ? (index + 1) % items.length :
      event.key === "ArrowUp" ? (index - 1 + items.length) % items.length :
      event.key === "Home" ? 0 : event.key === "End" ? items.length - 1 : -1;
    if (next >= 0) { event.preventDefault(); items[next].focus(); }
  };

  return <>
    <button className="icon-button browser-more-trigger" aria-label={tr("浏览器菜单")} title={tr("浏览器菜单")}
      ref={toolsTrigger} aria-haspopup="menu"
      aria-expanded={toolsOpen} aria-controls={id}
      onKeyDown={event => {
        if (event.key === "ArrowDown") {
          event.preventDefault(); setToolsOpen(true);
          if (toolsOpen) toolsMenu.current?.querySelector('[role="menuitem"]:not(:disabled)')?.focus();
        }
      }}
      onClick={() => { onToggle?.(); setToolsOpen(!toolsOpen); }}><MoreHorizontal size={17} /></button>
    {trailing}
    <div className="browser-more-menu" hidden={!toolsOpen} ref={toolsMenu}
      id={id} role="menu" tabIndex={-1} aria-label={tr("浏览器菜单")} onKeyDown={menuKey}
      onClick={event => {
        const item = event.target.closest('[role="menuitem"]');
        if (item && !item.closest(".vault-browser")) { setToolsOpen(false); toolsTrigger.current?.focus(); }
      }}>
      {children}
    </div>
  </>;
}
