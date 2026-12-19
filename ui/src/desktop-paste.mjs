// Address bars and ordinary inputs can send their contents to the guest
// (e.g. history suggestions) before Enter. Never insert WebView event data.
// The terminal and remote display own their rich paste and file handlers.
export function guardDesktopPaste(view, { native, nativeAvailable = () => true, connection, onError }) {
  const document = view.document;
  let pending;
  const cancel = () => { pending = null; };
  const snapshot = field => ({ start: field.selectionStart, end: field.selectionEnd, value: field.value });
  const intercept = async event => {
    const field = event.target;
    if (!nativeAvailable() || !field?.matches?.("input, textarea") || field.closest(".terminal-host, .remote-text-input")) return;
    if (event.type === "beforeinput" && !event.inputType?.startsWith("insertFromPaste")) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    if (event.type !== "paste" || field.disabled || field.readOnly || field.type === "file") return;
    // Consecutive pastes at the same caret must be inserted in order.
    const id = connection();
    if (pending?.field !== field) pending = { field, ...snapshot(field), tail: Promise.resolve() };
    const batch = pending;
    const valid = () => pending === batch && connection() === id && field.isConnected &&
      document.hasFocus() && document.activeElement === field && field.value === batch.value &&
      field.selectionStart === batch.start && field.selectionEnd === batch.end;
    const revision = native("clipboardRevision").catch(() => null);
    const insert = batch.tail.then(async () => {
      const before = await revision;
      if (typeof before !== "number" || !valid()) return;
      const text = await native("clipboardRead");
      if (!text || typeof text !== "string" || before !== await native("clipboardRevision") || !valid()) return;
      // Preserve the platform undo stack and issue the normal input event.
      document.execCommand("insertText", false, text);
      Object.assign(batch, snapshot(field));
    }).catch(error => {
      if (valid()) onError(error.message);
    });
    batch.tail = insert;
    await insert;
    if (pending === batch && batch.tail === insert) cancel();
  };
  view.addEventListener("paste", intercept, true);
  view.addEventListener("beforeinput", intercept, true);
  view.addEventListener("blur", cancel, true);
  return () => {
    cancel();
    view.removeEventListener("paste", intercept, true);
    view.removeEventListener("beforeinput", intercept, true);
    view.removeEventListener("blur", cancel, true);
  };
}
