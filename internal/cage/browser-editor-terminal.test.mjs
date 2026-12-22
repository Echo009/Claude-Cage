import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";
import { editorTerminal } from "./browser-editor-terminal.mjs";

// One page with an xterm and an ordinary textarea. Expressions run in a
// realm that persists between evaluations, as a BiDi sandbox does.
function page(origin = "http://127.0.0.1:18080") {
  const pasted = [];
  const element = (className) => ({
    localName: "textarea",
    classList: { contains: name => className.split(" ").includes(name) },
    dispatchEvent(event) {
      if (event.type === "paste") pasted.push({ field: this, text: event.clipboardData.getData("text/plain"), bubbles: event.bubbles });
      return true;
    },
  });
  const terminal = element("xterm-helper-textarea"), second = element("xterm-helper-textarea"), editor = element("inputarea");
  const document = { activeElement: terminal };
  class DataTransfer { #data = new Map(); setData(type, value) { this.#data.set(type, value); } getData(type) { return this.#data.get(type) ?? ""; } }
  class ClipboardEvent { constructor(type, init) { this.type = type; Object.assign(this, init); } }
  const realm = vm.createContext({ document, location: { origin }, DataTransfer, ClipboardEvent });
  let field = { available: true, context: "c".repeat(32) };
  return {
    pasted, terminal, second, editor, document,
    focus: (next) => { document.activeElement = next; },
    setField: (next) => { field = next; },
    options: (overrides = {}) => ({
      active: "tab-1", url: origin + "/?folder=%2Fwork",
      field: async () => field,
      evaluate: async (expression) => vm.runInContext(expression, realm),
      handle: () => "a".repeat(32),
      ...overrides,
    }),
  };
}

const bound = { id: "tab-1", context: "c".repeat(32) };
const path = "'/home/cage/.local/share/workbench/attachments/image-1.png' ";

test("an image path is pasted into the focused editor terminal it was checked for (#1834)", async () => {
  const p = page();
  const { terminal } = await editorTerminal({ ...bound, mode: "check" }, p.options());
  assert.equal(terminal, "a".repeat(32));
  assert.deepEqual(await editorTerminal({ ...bound, mode: "paste", terminal, text: path }, p.options()), { ok: true });
  assert.deepEqual(p.pasted, [{ field: p.terminal, text: path, bubbles: true }]);
});

test("other editor fields, other pages and other tabs are not editor terminals", async () => {
  const p = page();
  p.focus(p.editor);
  assert.deepEqual(await editorTerminal({ ...bound, mode: "check" }, p.options()), { terminal: "" });
  const other = page("https://example.com");
  assert.deepEqual(await editorTerminal({ ...bound, mode: "check" }, other.options({ url: "https://example.com/" })), { terminal: "" });
  // A look-alike address does not share the editor's origin.
  const lookalike = page();
  assert.deepEqual(await editorTerminal({ ...bound, mode: "check" }, lookalike.options({ url: "http://127.0.0.1.example.com:18080/?folder=%2Fwork" })), { terminal: "" });
  assert.deepEqual(await editorTerminal({ ...bound, mode: "check" }, p.options({ active: "tab-2" })), { terminal: "" });
  assert.deepEqual(p.pasted, []);
});

test("the path is not pasted after focus or the bound field changed", async () => {
  for (const change of [
    p => p.focus(p.second),
    p => p.focus(p.editor),
    p => p.setField({ available: true, context: "d".repeat(32) }),
    p => p.setField({ available: false }),
  ]) {
    const p = page();
    const { terminal } = await editorTerminal({ ...bound, mode: "check" }, p.options());
    change(p);
    await assert.rejects(editorTerminal({ ...bound, mode: "paste", terminal, text: path }, p.options()), /Input target changed/);
    assert.deepEqual(p.pasted, []);
  }
});

test("a paste needs its own check and a single-line text", async () => {
  const p = page();
  await assert.rejects(editorTerminal({ ...bound, mode: "paste", terminal: "b".repeat(32), text: path }, p.options()), /Input target changed/);
  const { terminal } = await editorTerminal({ ...bound, mode: "check" }, p.options());
  await assert.rejects(editorTerminal({ ...bound, mode: "paste", terminal, text: "a\nrm -rf ~" }, p.options()), /invalid/);
  assert.deepEqual(await editorTerminal({ ...bound, mode: "paste", terminal, text: path }, p.options()), { ok: true });
  // A check is used once.
  await assert.rejects(editorTerminal({ ...bound, mode: "paste", terminal, text: path }, p.options()), /Input target changed/);
  assert.equal(p.pasted.length, 1);
});
