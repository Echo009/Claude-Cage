import { randomUUID } from "node:crypto";

// The built-in editor's integrated terminal (#1834) runs as cage, without
// this display or a clipboard, so a program in it cannot read a pasted image.
// The host saves the image where that terminal can read it; this module only
// names the focused terminal and pastes the quoted path into the same xterm.
export const editorOrigin = "http://127.0.0.1:18080";
const token = /^[a-f0-9]{32}$/;

export function isEditorOrigin(url) {
  try { return new URL(url).origin === editorOrigin; } catch { return false; }
}

// Evaluated in the page's isolated sandbox. It reads the DOM, not page script.
const focusedTerminal = `(() => {
  const field = document.activeElement;
  return location.origin === ${JSON.stringify(editorOrigin)} && field?.localName === "textarea" &&
    field.classList.contains("xterm-helper-textarea") ? field : null;
})()`;

export function terminalCheck(handle) {
  return `(() => {
  const field = ${focusedTerminal};
  globalThis.pendingEditorTerminalPaste = field ? { handle: ${JSON.stringify(handle)}, field } : undefined;
  return Boolean(field);
})()`;
}

// xterm reads text/plain from a paste event and honours bracketed paste.
export function terminalPaste(handle, text) {
  return `(() => {
  const field = ${focusedTerminal}, held = globalThis.pendingEditorTerminalPaste;
  globalThis.pendingEditorTerminalPaste = undefined;
  if (!field || held?.handle !== ${JSON.stringify(handle)} || held.field !== field) return false;
  const data = new DataTransfer();
  data.setData("text/plain", ${JSON.stringify(text)});
  field.dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }));
  return true;
})()`;
}

// check: the handle of the editor terminal focused in the bound field, or "".
// paste: the text goes only to that terminal while it keeps the focus.
export async function editorTerminal(input, { active, url, field, evaluate, handle = () => randomUUID().replaceAll("-", "") }) {
  const bound = async () => {
    if (input.id !== active || !isEditorOrigin(url) || !token.test(input.context || "")) return false;
    const current = await field();
    return current.available === true && current.context === input.context;
  };
  if (input.mode === "check") {
    if (!(await bound())) return { terminal: "" };
    const id = handle();
    return { terminal: (await evaluate(terminalCheck(id))) === true ? id : "" };
  }
  if (input.mode !== "paste" || !token.test(input.terminal || "") || typeof input.text !== "string" ||
      !input.text || Buffer.byteLength(input.text) > 8192 || /[\r\n\0]/.test(input.text))
    throw new Error("Input target or text is invalid");
  if (!(await bound()) || (await evaluate(terminalPaste(input.terminal, input.text))) !== true)
    throw new Error("Input target changed");
  return { ok: true };
}
