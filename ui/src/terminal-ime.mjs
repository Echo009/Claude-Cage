import { isLinux } from "./platform.mjs";

// WebKitGTK can commit text on a 229 keydown without compositionstart.
// xterm then reads the textarea both for the key and for compositionend.
export function installTerminalIme(terminal) {
  if (!isLinux) return;
  const listeners = new AbortController();
  const on = (type, handler) => terminal.textarea.addEventListener(type, handler, { signal: listeners.signal });
  let composing = false;
  let direct = false;
  on("keydown", event => { direct = !composing && event.keyCode === 229; });
  on("keyup", () => { direct = false; });
  on("compositionstart", () => { composing = true; direct = false; });
  // A normal composition may still have its final beforeinput outstanding.
  const reset = () => { composing = false; direct = false; };
  on("compositionend", reset);
  on("blur", reset);
  on("beforeinput", event => {
    if (!direct || event.inputType !== "insertFromComposition" || !event.cancelable || !event.data) return;
    direct = false;
    event.preventDefault();
    terminal.input(event.data, true);
  });
  return () => listeners.abort();
}
