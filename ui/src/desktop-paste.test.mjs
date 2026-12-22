import test from "node:test";
import assert from "node:assert/strict";
import { guardDesktopPaste } from "./desktop-paste.mjs";

function fixture() {
  const actions = [], text = [], errors = [], listeners = {};
  const state = { version: 9, connected: "one", focused: true, local: false };
  const field = { matches: () => true, closest: () => false, isConnected: true,
    selectionStart: 3, selectionEnd: 3, value: "abc" };
  const view = {
    document: { activeElement: field, hasFocus: () => state.focused,
      execCommand: (command, _, value) => { assert.equal(command, "insertText"); text.push(value); } },
    addEventListener: (type, fn) => { listeners[type] = fn; },
    removeEventListener: type => { delete listeners[type]; },
  };
  const stop = guardDesktopPaste(view, {
    connection: () => state.connected,
    native: async action => {
      actions.push(action);
      if (action === "clipboardRevision") return state.version;
      if (state.local) throw new Error("local only");
      state.change?.();
      return "ordinary";
    },
    onError: error => errors.push(error),
  });
  const event = (type = "paste", inputType) => {
    const result = { type, inputType, target: field, preventDefault() { result.blocked = true; },
      stopImmediatePropagation() { result.stopped = true; },
      get clipboardData() { assert.fail("must not use unguarded paste text"); } };
    result.done = listeners[type](result);
    return result;
  };
  return { event, field, actions, errors, text, state, listeners, stop };
}

test("a path cannot become a guest history query or a transfer draft", async () => {
  const { state, event, errors, text, actions } = fixture();
  state.local = true;
  const paste = event();
  assert.ok(paste.blocked && paste.stopped);
  await paste.done;
  assert.deepEqual(errors, ["local only"]);
  assert.deepEqual(text, []);
  assert.ok(event("beforeinput", "insertFromPasteAsQuotation").blocked);
  assert.equal(event("beforeinput", "insertText").blocked, undefined);
  assert.deepEqual(actions, ["clipboardRevision", "clipboardRead"]);
  state.local = false;
  await event().done;
  assert.deepEqual(text, ["ordinary"]);
});

test("native field pastes cancel on clipboard, view, focus or selection changes", async () => {
  for (const mutate of [
    f => f.state.version++,
    f => { f.state.connected = "two"; },
    f => { f.state.focused = false; },
    f => f.listeners.blur(),
    f => { f.field.selectionEnd++; },
    f => { f.field.value = ""; },
    f => f.stop(),
  ]) {
    const f = fixture();
    f.state.change = () => mutate(f);
    await f.event().done;
    assert.deepEqual(f.text, []);
  }
});

test("dedicated rich-paste handlers keep ownership of their targets", () => {
  const f = fixture();
  f.field.closest = () => true;
  assert.equal(f.event().blocked, undefined);
  assert.deepEqual(f.actions, []);
});

test("two quick paste gestures both reach the focused field", async () => {
  const { event, text } = fixture();
  await Promise.all([event().done, event().done]);
  assert.deepEqual(text, ["ordinary", "ordinary"]);
});
