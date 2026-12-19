import { getKeycode, getKeysym } from "../.generated/novnc/core/input/util.js";
import { api, writeClipboard, nativeAvailable, native } from "./api";
import { translate } from "./message-catalog.mjs";
import { shortcutKey } from "./platform.mjs";
import { caretPollDelay, caretPollFast, caretFreshFor } from "./caret-poll.mjs";
import {
  readClipboardContent,
  transferFiles,
  hasFiles,
  imagePayload,
} from "./image-transfer";

// A user gesture starts every host clipboard access. Fences and serialization
// in the shared RFB patch ensure that repeated pastes are processed in order.
export function installRemoteInput(
  transport,
  container,
  { mode, systemClipboard = () => true, clipboardActive = () => window.cageSharedClipboardActive,
    syncClipboard = () => window.cageSyncClipboard(), onStatus, onFallback, isActive,
    insertText, insertComposition, caretRect, surface, inputLabel = "Cage 网页输入", tabId: getTargetId = () => "", pasteContent, preparePaste, setCopyContext, copyText },
) {
  const listeners = [],
    handled = new Set(),
    physical = new Set(),
    remote = new Map(),
    suspendedOption = new Map();
  let lastText = "",
    copyRequested = false,
    copyContext = "",
    copyRevision,
    copyTimer,
    pending = 0,
    composing = false,
    compositionTarget = "",
    compositionSession = "",
    compositionSequence = 0,
    previewContext = "",
    localPreedit = false,
    preedit = "",
    preview,
    caretState,
    caretKnown = false,
    caretTimer,
    caretWait = caretPollFast,
    lastAction = Date.now(),
    caretPending = false,
    nativeOwner = "",
    nativeTarget = "",
    nativeOwned = false,
    nativeFailed = false,
    pendingAlt = null,
    altGraph = false,
    controlPressedAt = -Infinity,
    lateSymbolComposition = false,
    pendingText = "",
    pendingTarget = "",
    pendingTimer,
    clickedField = false,
    disposed = false;
  const target = document.createElement("textarea");
  target.setAttribute("aria-label", translate(inputLabel));
  target.setAttribute("autocomplete", "off");
  target.setAttribute("autocapitalize", "off");
  target.setAttribute("wrap", "off");
  target.spellcheck = false;
  target.className = "remote-text-input";
  target.style.cssText = "position:fixed;left:0;top:0";
  container.append(target);
  const releaseKeyboardKey = transport.setKeyboardTarget(target);
  const on = (object, type, fn, options) => {
    object.addEventListener(type, fn, options);
    listeners.push(() => object.removeEventListener(type, fn, options));
  };
  const focused = () =>
    isActive() &&
    (nativeOwned || container.contains(document.activeElement) ||
      document.activeElement === target);
  const sharedClipboard = () => systemClipboard() && clipboardActive();
  const shortcutModifier = () => {
    return physical.has("ControlRight") ? [0xffe4, "ControlRight"] : [0xffe3, "ControlLeft"];
  };
  const cancelCopy = () => {
    copyContext = "";
    copyRevision = undefined;
    copyRequested = false;
    clearTimeout(copyTimer);
  };
  const prepareCopy = () => {
    if (!isActive() || disposed) return;
    // The shared clipboard delivers guest copies independently of RFB input.
    if (sharedClipboard()) {
      if (copyContext) cancelCopy();
      return;
    }
    copyContext = crypto.randomUUID().replaceAll("-", "");
    copyRevision = nativeAvailable() ? native("clipboardRevision").catch(() => undefined) : Promise.resolve(undefined);
    const context = copyContext;
    void setCopyContext?.(context, () => !disposed && isActive() && context === copyContext).catch(() => {
      if (copyContext === context) cancelCopy();
    });
  };
  const deactivateNative = () => {
    const owner = nativeOwner;
    nativeOwned = false;
    nativeOwner = "";
    nativeTarget = "";
    if (!owner) return;
    if (composing) {
      queueComposition({ mode: "cancel" });
      resetComposition();
    }
    void native("remoteInput", { operation: "deactivate", owner }).catch(() => {});
  };
  // Native IME is used only when the shell sets cageNativeIMEAvailable.
  // Windows does not: a Win32 edit beside WebView2 dropped Microsoft Pinyin's
  // first key (#940) and stalled composition in the built-in browser (#1552).
  // macOS and Linux still set the flag. The terminal keeps its own input path.
  // WebView2 then delivers a chosen phrase one character at a time, so those
  // characters are coalesced only in that host.
  const webviewComposition = () => Boolean(window.chrome?.webview);
  const updateNative = (rect) => {
    if (nativeFailed || !window.cageNativeIMEAvailable || !nativeAvailable() || !focused()) return;
    if (!nativeOwned && composing) return;
    const operation = nativeOwned ? "caret" : "activate";
    if (!nativeOwned) { nativeOwner = crypto.randomUUID(); nativeTarget = getTargetId(); nativeOwned = true; }
    const owner = nativeOwner;
    void native("remoteInput", { operation, owner, ...rect }).then((accepted) => {
      if (owner !== nativeOwner) return;
      if (!accepted || disposed) {
        deactivateNative();
        nativeFailed = !accepted;
      }
    }).catch(() => { if (owner === nativeOwner) { deactivateNative(); nativeFailed = true; } });
  };
  const position = (x, y) => {
    const left = Math.max(0, Math.min(x, window.innerWidth - 1));
    target.style.left = `${left}px`;
    target.style.top = `${Math.max(0, Math.min(y, window.innerHeight - 24))}px`;
    if (webviewComposition()) {
      // A 1px textarea scrolls its Pinyin text under the IME candidate window.
      // Give the invisible control room for preedit without wrapping.
      target.style.width = `${Math.min(480, window.innerWidth - left)}px`;
      target.style.whiteSpace = "pre";
    }
  };
  const showPreedit = () => {
    const allowed = (localPreedit && !caretState?.password) ||
      (previewContext && previewContext === caretState?.context &&
        !caretState.password && caretState.target === compositionTarget);
    const visible = composing && preedit && allowed &&
      compositionTarget === getTargetId() && isActive();
    if (!visible) { if (preview) preview.hidden = true; return; }
    if (!preview) {
      preview = document.createElement("span");
      preview.className = "remote-preedit";
      preview.setAttribute("aria-hidden", "true");
      container.append(preview);
    }
    const height = parseFloat(target.style.height) || 20;
    preview.textContent = preedit;
    preview.style.left = target.style.left;
    preview.style.top = target.style.top;
    preview.style.fontSize = `${height * 0.75}px`;
    preview.style.lineHeight = `${height}px`;
    preview.hidden = false;
  };
  const syncCaret = async () => {
    if (!caretRect || caretPending || disposed || !isActive()) return;
    caretPending = true;
    const id = getTargetId();
    if (nativeOwned && nativeTarget !== id) deactivateNative();
    try {
      const value = await caretRect(compositionSession);
      if (disposed || !isActive() || id !== getTargetId()) return;
      if (["text", "pointer", "default"].includes(value?.cursor)) {
        const canvas = surface?.() || container.querySelector("canvas");
        canvas?.style?.setProperty("cursor", value.cursor, "important");
      }
      caretState = value?.available ? { ...value, target: id, time: Date.now() } : null;
      caretKnown = true;
      if (!value?.available) { showPreedit(); deactivateNative(); return; }
      if (!value.rect || value.rect[3] <= 0) return;
      // Guest preedit advances its caret on each keystroke. Keep the WebView2
      // textarea at the start of the composition so the host IME stays anchored.
      if (composing && webviewComposition()) { showPreedit(); return; }
      const canvas = surface?.() || container.querySelector("canvas");
      const width = value.width || canvas?.width, imageHeight = value.height || canvas?.height;
      if (!width || !imageHeight) return;
      const bounds = canvas.getBoundingClientRect();
      const height = Math.max(1, value.rect[3] / imageHeight * bounds.height);
      target.style.height = `${height}px`;
      target.style.lineHeight = `${height}px`;
      const x = bounds.left + (value.rect[0] / width) * bounds.width;
      const y = bounds.top + (value.rect[1] / imageHeight) * bounds.height;
      position(x, y);
      showPreedit();
      updateNative({ x, y, height });
    } catch {} finally { caretPending = false; }
  };
  const pollCaret = async () => {
    if (focused()) await syncCaret();
    if (disposed) return;
    caretWait = caretPollDelay(Date.now() - lastAction);
    caretTimer = setTimeout(pollCaret, caretWait);
  };
  if (caretRect) caretTimer = setTimeout(pollCaret, 0);
  const acted = () => {
    lastAction = Date.now();
    // A slow wait scheduled while the viewer was quiet must not delay the
    // readings that follow their input.
    if (!caretRect || disposed || caretWait <= caretPollFast) return;
    clearTimeout(caretTimer);
    caretWait = caretPollFast;
    caretTimer = setTimeout(pollCaret, caretWait);
  };
  const bounds = container.getBoundingClientRect();
  position(bounds.left + 12, bounds.top + 12);
  on(
    container,
    "pointerdown",
    (event) => {
      acted();
      flushText();
      caretKnown = false;
      if (webviewComposition()) clickedField = true;
      // Cancel before noVNC queues a click into another remote field.
      if (composing) {
        if (compositionSession) queueComposition({ mode: "cancel" });
        resetComposition();
        const owner = nativeOwner;
        if (owner) void native("remoteInput", { operation: "cancel", owner }).catch(() => {});
        target.blur();
      }
      position(event.clientX, event.clientY);
      if (event.isTrusted && event.button === 0) prepareCopy();
    },
    true,
  );
  // A WebView2 phrase belongs to the tab that accepted the keys. One browser
  // view serves every tab, and focus can move before this short timer writes.
  const sendConfirmedText = (text, targetId = getTargetId()) => {
    insertText(text, { committed: true, target: targetId }).catch(() => {
      onFallback(text, "文字输入未完成，请重新连接画面后重试");
    });
  };
  const flushText = () => {
    if (!pendingText) return;
    clearTimeout(pendingTimer);
    const text = pendingText;
    const targetId = pendingTarget;
    pendingText = "";
    pendingTarget = "";
    sendConfirmedText(text, targetId);
  };
  const commit = (text) => {
    if (disposed || !isActive() || !text) return;
    if (!webviewComposition()) {
      insertText(text).catch(() => {
        if (!disposed) onStatus("文字输入未完成，请重新连接画面后重试");
      });
      return;
    }
    const targetId = getTargetId();
    if (pendingText && pendingTarget !== targetId) flushText();
    // A single input event can contain an entire phrase or dictation. Keep it
    // intact and send it directly when it does not fit in the burst buffer.
    if (pendingText.length + text.length > 1024) flushText();
    if (text.length >= 1024) {
      sendConfirmedText(text, targetId);
      return;
    }
    if (!pendingText) pendingTimer = setTimeout(flushText, 8);
    pendingText += text;
    pendingTarget = targetId;
  };
  // ASCII punctuation is left to the host input method so it can choose e.g.
  // fullwidth "？". Some methods (Sogou) never answer with an input event, so
  // the key would be dropped and the surface appears stuck. Each such key
  // waits, bound to the target it was pressed in, for one answer. Without one
  // by its release or a short wait the literal character is committed, and a
  // later answer for that key is discarded so only one of the two is sent.
  const symbols = [];
  // Punctuation answers only: emoji and dictated text are never discarded.
  const symbolAnswer = /^[\p{P}\p{Sm}\p{Sc}\p{Sk}]{1,2}$/u;
  const forgetSymbol = (entry) => {
    clearTimeout(entry.timer);
    const index = symbols.indexOf(entry);
    if (index >= 0) symbols.splice(index, 1);
  };
  const cancelSymbols = () => {
    for (const entry of symbols) clearTimeout(entry.timer);
    symbols.length = 0;
  };
  const symbolTargetValid = (entry) =>
    !disposed && entry.target === getTargetId() && focused();
  const fallbackSymbol = (entry) => {
    if (entry.state !== "pending") return;
    clearTimeout(entry.timer);
    // A different tab or a lost focus must not receive the earlier key.
    if (composing || !symbolTargetValid(entry)) { forgetSymbol(entry); return; }
    entry.state = "committed";
    commit(entry.text);
    entry.timer = setTimeout(() => forgetSymbol(entry), 1000);
  };
  // Returns true when this input answers a pending key and must not be sent.
  const answerSymbol = (text) => {
    const entry = symbols[0];
    if (!entry || !symbolAnswer.test(text)) return false;
    forgetSymbol(entry);
    return entry.state === "committed" || !symbolTargetValid(entry);
  };
  const queueComposition = (value) => {
    const targetId = compositionTarget;
    if (!insertComposition || !compositionSession || !targetId || disposed ||
        (!isActive() && value.mode !== "cancel")) return;
    // Reserve the shared RFB input queue in this event handler. Deferring this
    // call to another promise would let the next Enter overtake the commit.
    const session = compositionSession;
    insertComposition(targetId, { session, sequence: compositionSequence++, ...value }).then(result => {
      // Wait for the guest to validate the focused field before showing any
      // local text. A cached caret can still describe the previous field.
      if (value.mode === "begin" && composing && session === compositionSession &&
          result?.available && result.preedit_supported === false && !result.password) {
        previewContext = result.context;
        showPreedit();
      }
    }).catch((error) => {
        if (!disposed && value.mode !== "cancel")
          say(error.message || "输入法组合文字未能同步");
    });
  };
  const resetComposition = () => {
    composing = false;
    preedit = "";
    previewContext = "";
    localPreedit = false;
    showPreedit();
    compositionTarget = "";
    compositionSession = "";
    target.value = "";
  };
  const startComposition = () => {
    acted();
    flushText();
    // A click can move guest focus to a field whose input context replaces
    // the one just read, and the session begun with it then expires. Keep the
    // first composition after a click local; insertText re-reads the field.
    const afterClick = clickedField;
    clickedField = false;
    // A late answer may also arrive as a composition. Its key already sent
    // the literal character, so the composition must not send it again.
    lateSymbolComposition = symbols.some(entry => entry.state === "committed");
    cancelSymbols();
    composing = true;
    compositionTarget = getTargetId();
    if (insertComposition && !afterClick && caretState?.context && caretState.target === compositionTarget &&
        Date.now() - caretState.time < caretFreshFor) {
      compositionSession = crypto.randomUUID().replaceAll("-", "");
      compositionSequence = 0;
      queueComposition({ mode: "begin", context: caretState.context });
    } else if (webviewComposition() && afterClick && !caretState?.password) {
      localPreedit = true;
    }
    void syncCaret();
  };
  on(target, "compositionstart", startComposition);
  on(target, "compositionupdate", () => {
    void syncCaret();
  });
  const endComposition = (text) => {
    const late = lateSymbolComposition;
    lateSymbolComposition = false;
    if (composing && late && symbolAnswer.test(text)) {
      if (compositionSession) queueComposition({ mode: "cancel" });
    } else if (composing) {
      if (compositionSession) queueComposition({ mode: "commit", text, selectionStart: 0, selectionEnd: 0 });
      else if (compositionTarget === getTargetId()) commit(text);
    }
    resetComposition();
    void syncCaret();
  };
  on(target, "compositionend", (event) => endComposition(event.data || ""));
  on(target, "input", (event) => {
    if (document.activeElement !== target) {
      cancelSymbols();
      if (!composing) target.value = "";
      return;
    }
    if (composing || event.isComposing) {
      preedit = target.value;
      showPreedit();
      if (compositionSession && ["insertCompositionText", "insertFromComposition", "deleteContentBackward", "deleteCompositionText"].includes(event.inputType)) {
        queueComposition({
          mode: "update",
          text: target.value,
          selectionStart: target.selectionStart ?? target.value.length,
          selectionEnd: target.selectionEnd ?? target.value.length,
        });
      }
      return;
    }
    // WebKit may deliver the final input after compositionend. That text has
    // already been sent. Input without composition covers emoji and dictation.
    if (
      !["insertFromComposition", "insertCompositionText"].includes(
        event.inputType,
      )
    && !answerSymbol(target.value))
      commit(target.value);
    target.value = "";
  });
  on(target, "blur", () => {
    flushText();
    cancelSymbols();
    if (nativeOwned) return;
    if (composing && compositionSession) queueComposition({ mode: "cancel", text: "", selectionStart: 0, selectionEnd: 0 });
    resetComposition();
  });
  on(document, "focusin", (event) => {
    if (!container.contains(event.target)) { cancelCopy(); cancelSymbols(); }
    if (nativeOwned && !container.contains(event.target)) deactivateNative();
  });
  on(document, "pointerdown", (event) => {
    if (!container.contains(event.target)) cancelCopy();
  }, true);
  on(window, "cage-native-input", (event) => {
    const value = event.detail;
    if (disposed || !value || value.owner !== nativeOwner) return;
    if (value.kind === "deactivated") {
      nativeOwned = false;
      nativeOwner = "";
      if (composing && compositionSession) queueComposition({ mode: "cancel" });
      resetComposition();
      return;
    }
    if (!isActive() || nativeTarget !== getTargetId()) { deactivateNative(); return; }
    if (value.kind === "compositionstart") startComposition();
    else if (value.kind === "compositionupdate" && composing) {
      preedit = value.text || "";
      showPreedit();
      queueComposition({ mode: "update", text: value.text, selectionStart: value.selectionStart, selectionEnd: value.selectionEnd });
    } else if (value.kind === "compositionend") endComposition(value.text || "");
    else if (value.kind === "input") { if (!answerSymbol(value.text || "")) commit(value.text); }
    else if (["keydown", "keyup"].includes(value.kind)) {
      const key = new KeyboardEvent(value.kind, { ...value, bubbles: true, cancelable: true });
      key.cageNativeTextKey = value.textKey;
      key.cageNativeInput = true;
      target.dispatchEvent(key);
    }
  });
  // Alt+click and Alt+drag need the modifier in the guest before the button.
  on(container, "pointerdown", event => {
    sendPendingAlt();
    if (event.altKey) restoreOption();
  }, true);
  on(container, "pointerup", () => {
    acted();
    setTimeout(() => void syncCaret(), 50);
  });
  // Scrolling moves the caret without moving focus.
  on(container, "wheel", event => {
    if (event.altKey) restoreOption();
    acted();
  }, { capture: true, passive: true });
  const say = (text) => {
    if (!disposed) onStatus(text);
  };
  const shortcutKeys = (key, shift = false) => {
    const modifier = shortcutModifier();
    const keys = [[...modifier, true]];
    if (shift) keys.push([0xffe1, "ShiftLeft", true]);
    keys.push([key.charCodeAt(0), "Key" + key.toUpperCase(), true], [key.charCodeAt(0), "Key" + key.toUpperCase(), false]);
    if (shift && !physical.has("ShiftLeft")) keys.push([0xffe1, "ShiftLeft", false]);
    if (!physical.has(modifier[1])) keys.push([...modifier, false]);
    return keys;
  };
  const chord = (key, shift = false) => {
    flushText();
    shortcutKeys(key, shift).forEach(value => transport.sendKey(...value));
  };
  const receiveCopy = async ({ id, text, clipboard, context, document: sourceDocument, error }) => {
    if (sharedClipboard()) return;
    const valid = () => !disposed && Boolean(copyContext) && context === copyContext && id === getTargetId() && focused() &&
      document.visibilityState !== "hidden" && (nativeOwned || document.hasFocus());
    if (!valid()) return;
    if (error) { copyRequested = false; clearTimeout(copyTimer); say("复制未完成，请重新选择内容后重试。"); return; }
    const revision = copyRevision;
    let content = { text };
    try {
      const expected = await revision;
      if (!valid()) return;
      if (clipboard) {
        const limit = clipboard.mime === "image/png" ? 20 * 1024 * 1024 : 2 * 1024 * 1024;
        if (!["text/plain", "image/png"].includes(clipboard.mime) || !Number.isInteger(clipboard.size) || clipboard.size < 0 || clipboard.size > limit) return;
        content = await api("/browser/clipboard", { id: clipboard.id, tab: id, context, document: sourceDocument });
        if (!valid()) return;
      }
      if (typeof content.text === "string") {
        if (new TextEncoder().encode(content.text).length > 2 * 1024 * 1024) return;
        lastText = content.text;
      } else if (typeof content.png !== "string" || content.png.length > 28 * 1024 * 1024) return;
      copyRequested = false;
      clearTimeout(copyTimer);
      if (nativeAvailable()) {
        if (typeof expected !== "number") throw new Error("无法确认本机剪贴板版本，请重新复制。");
        const result = await native("clipboardSyncWrite", { ...content, revision: expected });
        if (result?.superseded) { if (valid()) say("本机剪贴板已更新，请重新复制客机内容。"); return; }
      } else if (typeof content.png === "string") {
        const bytes = Uint8Array.from(atob(content.png), character => character.charCodeAt(0));
        if (bytes.length > 20 * 1024 * 1024) return;
        await navigator.clipboard.write([new ClipboardItem({ "image/png": new Blob([bytes], { type: "image/png" }) })]);
      } else {
        await writeClipboard(content.text);
      }
      if (valid()) say("已复制到本机");
    } catch (error) {
      if (!valid()) return;
      if (typeof content.text === "string") onFallback(content.text, "请在这里复制到本机。");
      else say(error.name === "NotAllowedError" ? "浏览器未允许写入图片剪贴板，请允许剪贴板访问后重试。" : error.message || "复制内容读取失败，请重试。");
    }
  };
  const waitForCopy = () => {
    if (!copyRequested) return;
    clearTimeout(copyTimer);
    copyTimer = setTimeout(() => {
      copyRequested = false;
      onFallback(lastText, "未收到新的选中文本，可在这里复制 Cage 剪贴板。");
    }, 1600);
  };
  const copy = (key = "c") => {
    if (disposed || !isActive()) return;
    flushText();
    copyRequested = true;
    say("正在复制所选文本…");
    clearTimeout(copyTimer);
    if (sharedClipboard()) { chord(key); copyRequested = false; return; }
    prepareCopy();
    if (copyText) {
      const context = copyContext, id = getTargetId();
      const valid = () => !disposed && isActive() && context === copyContext && id === getTargetId() &&
        document.visibilityState !== "hidden" && (nativeOwned || document.hasFocus());
      return transport.runKeyAction(async sendKey => {
        const before = await caretRect?.();
        const sendCopy = async () => {
          if (!valid()) throw new Error("复制窗口已变化，请重新选择文本。");
          for (const value of shortcutKeys(key)) await sendKey(...value);
        };
        const content = await copyText(sendCopy, valid, { id, context, key });
        if (content === undefined) { await sendCopy(); waitForCopy(); return; }
        const after = await caretRect?.();
        if (before?.available && (!after?.available || before.context !== after.context)) throw new Error("复制位置已变化，请重新选择文本。");
        if (valid()) await receiveCopy({ ...content, id, context });
      }).catch(error => { if (valid()) say(error.message || "未收到新的选中文本，请重新选择后复制。"); });
    }
    chord(key);
    waitForCopy();
  };
  const paste = (text) => {
    if (disposed) return false;
    flushText();
    pending++;
    say("正在粘贴…");
    transport.focus();
    transport.pasteText(text).then(
      () => {
        pending--;
        say(pending ? "正在粘贴…" : "已粘贴");
      },
      () => {
        pending--;
        say("粘贴连接未就绪，请重新连接画面后重试");
      },
    );
    return true;
  };
  const receive = (content, preparation = preparePaste?.()) => {
    if (disposed || !isActive()) { preparation?.dispose(); return; }
    flushText();
    pending++;
    say("正在传递剪贴板内容…");
    transport.focus();
    return pasteContent(content, preparation).then(
      () => {
        pending--;
        say(pending ? "正在粘贴…" : "已传递到当前输入位置");
      },
      (error) => {
        pending--;
        if (error.name === "NotAllowedError" && !disposed) {
          onFallback(
            "",
            "浏览器未允许读取剪贴板。图片可直接拖入画面；文本可在这里粘贴。",
          );
          return;
        }
        say(error.message || "图片或文本未能传入，请重新连接后重试");
      },
    ).finally(() => preparation?.dispose());
  };
  const readAndPaste = (shift = false) => {
    if (disposed || !isActive()) return;
    flushText();
    if (sharedClipboard()) {
      const id = getTargetId();
      say("正在粘贴…");
      return transport.runKeyAction(async sendKey => {
        const before = await caretRect?.();
        await syncClipboard();
        const after = await caretRect?.();
        if (disposed || !isActive() || id !== getTargetId() ||
            (before?.available && (!after?.available || before.context !== after.context))) {
          throw new Error("粘贴位置已切换，请回到原输入位置重试");
        }
        for (const key of shortcutKeys("v", shift)) await sendKey(...key);
        say("已粘贴");
      }).catch(error => say(error.message || "剪贴板尚未同步，请重新复制后重试"));
    }
    const preparation = preparePaste?.();
    return receive(readClipboardContent(), preparation);
  };
  on(transport.events, "clipboard", async (event) => {
    lastText = event.detail.text;
    if (sharedClipboard()) {
      copyRequested = false;
      clearTimeout(copyTimer);
      return;
    }
    if (copyRequested) await receiveCopy({ id: getTargetId(), text: lastText, context: copyContext });
  });
  // Electron opens its menu bar after a lone Alt press and release. Alt+Tab
  // would produce exactly that once blur releases held keys, so outside Mac
  // mode Alt waits for the next key, click or its own release.
  const sendPendingAlt = () => {
    if (!pendingAlt) return;
    const [sym, code] = pendingAlt;
    pendingAlt = null;
    transport.sendKey(sym, code, true);
    remote.set(code, sym);
  };
  // A modifier can be held by noVNC, by an earlier chord or still be pending.
  // Keep it released across word repeats or AltGr text, then restore it only
  // for another gesture.
  const suspendKeys = (codes) => {
    for (const code of codes) {
      if (!physical.has(code) || suspendedOption.has(code)) continue;
      let sym = remote.get(code);
      if (sym !== undefined) {
        transport.sendKey(sym, code, false);
        remote.delete(code);
      } else if (pendingAlt?.[1] === code) {
        sym = pendingAlt[0];
        pendingAlt = null;
      } else sym = releaseKeyboardKey?.(code);
      if (sym != null) suspendedOption.set(code, sym);
    }
  };
  const suspendOption = () => suspendKeys(["AltLeft", "AltRight"]);
  // The unshifted and shifted symbols of each key without a letter on a US
  // layout. Without AltGr text, Chromium reports the key's own symbol for the
  // current Shift state (Ctrl+Alt+. stays a shortcut). Anything else was
  // produced by the layout: German AltGr+Q is @, Spanish AltGr+2 is @.
  const keySymbols = {
    Backquote: "`~", Digit1: "1!", Digit2: "2@", Digit3: "3#", Digit4: "4$", Digit5: "5%", Digit6: "6^",
    Digit7: "7&", Digit8: "8*", Digit9: "9(", Digit0: "0)", Minus: "-_", Equal: "=+", BracketLeft: "[{",
    BracketRight: "]}", Backslash: "\\|", Semicolon: ";:", Quote: "'\"", Comma: ",<", Period: ".>",
    Slash: "/?", NumpadDivide: "/", NumpadMultiply: "*", NumpadSubtract: "-", NumpadAdd: "+", NumpadDecimal: ".",
  };
  // Windows reports AltGr text with ctrlKey and altKey, like a shortcut. Only
  // WebView2 takes this path: it needs AltGr evidence (an AltGraph key or
  // state, or the synthetic Control that Windows sends with right Alt) and a
  // symbol that the physical key does not produce by itself.
  const altGrText = (event, code) => {
    if (!webviewComposition() || mode() === "mac" || composing || event.isComposing || event.keyCode === 229 ||
        !event.ctrlKey || !event.altKey || event.metaKey || [...event.key].length !== 1) return false;
    if (!altGraph && event.getModifierState?.("AltGraph") !== true) return false;
    const point = event.key.codePointAt(0);
    if (point > 127) return true;
    const own = keySymbols[code];
    return point > 32 && point < 127 && !/[a-z0-9]/i.test(event.key) &&
      event.key !== (own?.[event.shiftKey ? 1 : 0] ?? own?.[0]);
  };
  const restoreOption = () => {
    for (const [code, sym] of suspendedOption) {
      transport.sendKey(sym, code, true);
      remote.set(code, sym);
    }
    suspendedOption.clear();
  };
  const release = () => {
    pendingAlt = null;
    altGraph = false;
    suspendedOption.clear();
    flushText();
    cancelCopy();
    cancelSymbols();
    for (const [code, keysym] of remote) transport.sendKey(keysym, code, false);
    remote.clear();
    physical.clear();
    handled.clear();
  };
  // Switching windows or hiding the page ends every held key, as blur does.
  on(window, "cage-window-deactivated", () => release());
  on(document, "visibilitychange", () => {
    if (document.visibilityState === "hidden") release();
  });
  on(window, "blur", () => release());
  on(
    document,
    "keydown",
    (event) => {
      if (pendingText && (composing || event.isComposing || event.metaKey || event.ctrlKey ||
          [...(event.key || "")].length !== 1 || event.key.codePointAt(0) <= 127)) flushText();
      if (!focused()) return;
      acted();
      if ((event.isTrusted || event.cageNativeInput) && (!copyContext || ["Enter", " ", "Tab"].includes(event.key) ||
          event.ctrlKey || event.metaKey || event.altKey)) prepareCopy();
      // A system shortcut such as Win+Space can consume Meta keyup without
      // a blur. Release only the stale key, before forwarding the next chord
      // or AltGr text.
      if (event.key !== "Meta" && !event.metaKey && mode() !== "mac") {
        for (const code of ["MetaLeft", "MetaRight"]) {
          if (physical.delete(code)) releaseKeyboardKey?.(code);
        }
      }
      // Windows sends AltGr as a synthetic left Control followed at once by
      // right Alt. That pair is only evidence: the keys keep their usual path.
      const pressed = getKeycode(event);
      if (mode() !== "mac" && !physical.has(pressed)) {
        if (pressed === "ControlLeft") controlPressedAt = event.timeStamp;
        else if (pressed === "AltRight" && ["Alt", "AltGraph"].includes(event.key))
          altGraph = event.key === "AltGraph" || (event.ctrlKey && physical.has("ControlLeft") &&
            event.timeStamp - controlPressedAt < 50);
      }
      if (event.key === "Alt" && mode() !== "mac") {
        const code = getKeycode(event);
        physical.add(code);
        if (!remote.has(code) && !suspendedOption.has(code)) pendingAlt = [getKeysym(event), code];
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      if (altGrText(event, pressed)) {
        // Send the text now, before Alt reaches the guest and with noVNC's
        // Control released: an account types ASCII as keys, which a held
        // modifier would turn into a shortcut. A later chord restores them.
        suspendKeys(["ControlLeft", "ControlRight", "AltLeft", "AltRight"]);
        flushText();
        sendConfirmedText(event.key);
        handled.add(pressed);
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      sendPendingAlt();
      if (
        composing ||
        event.isComposing ||
        event.keyCode === 229 ||
        ["Process", "Dead"].includes(event.key)
      ) {
        // Leave composition keys to the host IME. The guest receives the
        // composition text through the authenticated browser IME endpoint.
        event.stopImmediatePropagation();
        return;
      }
      const code = getKeycode(event),
        mapping = mode() === "mac",
        malformedCommandLetter =
          event.metaKey &&
          /^Key[A-Z]$/.test(code) &&
          !/^[a-z]$/i.test(event.key),
        key = malformedCommandLetter ? code[3].toLowerCase() : shortcutKey(event, code);
      const wordEdit = mapping && event.altKey && !event.metaKey && !event.ctrlKey &&
        (["ArrowLeft", "ArrowRight"].includes(event.key) ||
         (!event.shiftKey && ["Backspace", "Delete"].includes(event.key)));
      if (!wordEdit && event.altKey && !["Shift", "Alt", "AltGraph"].includes(event.key)) restoreOption();
      if (["Shift", "Control", "Alt", "AltGraph", "Meta"].includes(event.key)) physical.add(code);
      if (event.key === "Shift") {
        const sym = getKeysym(event);
        transport.sendKey(sym, code, true);
        remote.set(code, sym);
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      if (event.key === "Enter" && event.shiftKey && !event.metaKey && !event.ctrlKey && !event.altKey) {
        // Native IME focus can change after Shift was pressed. RFB carries
        // modifier key events, not the Enter event's shiftKey flag.
        const shift = physical.has("ShiftRight") ? [0xffe2, "ShiftRight"] : [0xffe1, "ShiftLeft"];
        const sym = getKeysym(event);
        if (!remote.has(shift[1])) transport.sendKey(...shift, true);
        transport.sendKey(sym, code, true);
        transport.sendKey(sym, code, false);
        if (physical.has(shift[1])) remote.set(shift[1], shift[0]);
        else transport.sendKey(...shift, false);
        handled.add(code);
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      if (
        mapping &&
        event.metaKey &&
        ["Shift", "Control", "Alt"].includes(event.key)
      ) {
        const sym = getKeysym(event);
        transport.sendKey(sym, code, true);
        remote.set(code, sym);
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      const clipboard =
        (event.metaKey || event.ctrlKey) &&
        !event.altKey &&
        ((!event.shiftKey && ["c", "x"].includes(key)) || key === "v");
      if (clipboard) {
        event.stopImmediatePropagation();
        handled.add(code);
        if (key === "v") {
          if (nativeAvailable() || event.key.toLowerCase() !== "v") {
            event.preventDefault();
            void readAndPaste(event.shiftKey);
          } else {
            target.value = "";
            target.focus({ preventScroll: true });
          }
        } else {
          event.preventDefault();
          copy(key);
        }
        return;
      }
      if (wordEdit || (mapping && event.metaKey &&
          !["Meta", "Shift", "Control", "Alt", "CapsLock"].includes(event.key))) {
        let sym = getKeysym(event);
        if (
          (malformedCommandLetter || sym === null || sym < 32) &&
          /^Key[A-Z]$/.test(code)
        )
          sym = (event.shiftKey ? code[3] : code[3].toLowerCase()).codePointAt(
            0,
          );
        if (sym !== null) {
          const held = (p) => [...physical].some((c) => c.startsWith(p)),
            modifier = shortcutModifier(),
            shift = physical.has("ShiftRight")
              ? [0xffe2, "ShiftRight"]
              : [0xffe1, "ShiftLeft"];
          transport.sendKey(...modifier, true);
          // Ctrl must be down before releasing Option to avoid a lone Alt
          // tap opening the application menu.
          if (wordEdit) suspendOption();
          if (event.shiftKey && !remote.has(shift[1])) transport.sendKey(...shift, true);
          transport.sendKey(sym, code, true);
          transport.sendKey(sym, code, false);
          if (event.shiftKey && !held("Shift")) transport.sendKey(...shift, false);
          if (!held("Control")) transport.sendKey(...modifier, false);
          event.preventDefault();
          event.stopImmediatePropagation();
          handled.add(code);
          return;
        }
      }
      if (mapping && event.key === "Meta") event.stopImmediatePropagation();
      const altGr = event.ctrlKey && event.altKey;
      const nonTextSurface = Boolean(caretRect && caretKnown && !caretState?.available);
      if (!event.metaKey && (!event.ctrlKey || altGr) && [...event.key].length === 1 &&
          event.key.codePointAt(0) > 127) {
        // Fullwidth punctuation and Windows AltGr symbols may arrive without a
        // composition session. Sending them as X11 keysyms can drop them in Xvnc.
        event.preventDefault();
        event.stopImmediatePropagation();
        handled.add(code);
        commit(event.key);
      } else if (!event.cageNativeTextKey && !event.metaKey && !event.ctrlKey && !event.altKey &&
          !nonTextSurface && event.key.length === 1 && /[^a-zA-Z0-9 ]/.test(event.key)) {
        // Let the host input method choose punctuation (e.g. ? -> ？).
        // The resulting input event carries the actual character to insert.
        // If it never arrives (some third-party methods), submit the literal
        // key on release or after a short wait instead of dropping it.
        const entry = { code, text: event.key, target: getTargetId(), state: "pending" };
        entry.timer = setTimeout(() => fallbackSymbol(entry), 150);
        symbols.push(entry);
        event.stopImmediatePropagation();
      }
    },
    true,
  );
  on(
    document,
    "keyup",
    (event) => {
      const code = getKeycode(event);
      // The host input method had no answer for this punctuation key; commit
      // the literal character before its release could reach noVNC.
      const symbol = symbols.find(entry => entry.state === "pending" && entry.code === code);
      if (symbol) {
        fallbackSymbol(symbol);
        event.stopImmediatePropagation();
        return;
      }
      // noVNC ignores releases for keys it never sent. Let keyup through so a
      // modifier pressed before composition can still be released normally.
      physical.delete(code);
      // noVNC no longer holds a suspended Alt, or never saw a pending one.
      // Control still reaches noVNC, which may hold it for AltGr detection.
      const suspended = suspendedOption.delete(code) && code.startsWith("Alt");
      if (code === "AltRight") altGraph = false;
      if (pendingAlt?.[1] === code) {
        const [sym] = pendingAlt;
        pendingAlt = null;
        if (focused()) {
          transport.sendKey(sym, code, true);
          transport.sendKey(sym, code, false);
        }
        event.preventDefault();
        event.stopImmediatePropagation();
        return;
      }
      if (remote.has(code)) {
        transport.sendKey(remote.get(code), code, false);
        remote.delete(code);
        event.stopImmediatePropagation();
        return;
      }
      if (
        handled.delete(code) || suspended ||
        (focused() && mode() === "mac" && event.key === "Meta")
      )
        event.stopImmediatePropagation();
      else if (focused() && !composing && caretRect)
        setTimeout(() => void syncCaret(), 35);
    },
    true,
  );
  on(
    document,
    "paste",
    (event) => {
      if (!isActive() || (!focused() && event.target !== target)) return;
      event.preventDefault();
      event.stopImmediatePropagation();
      const files = transferFiles(event.clipboardData);
      if (files.length === 1 && files[0].type.startsWith("image/")) {
        const preparation = preparePaste?.();
        receive(imagePayload(files[0]), preparation);
      } else if (files.length) {
        receive({ files, kind: "paste" });
      } else if (event.clipboardData.types.includes("text/plain"))
        paste(event.clipboardData.getData("text/plain"));
      else say("剪贴板中没有可粘贴的图片或文本");
    },
    true,
  );
  on(container, "dragover", (event) => {
    if (!isActive() || !hasFiles(event.dataTransfer)) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "copy";
  });
  on(container, "drop", (event) => {
    if (!isActive() || !hasFiles(event.dataTransfer)) return;
    event.preventDefault();
    event.stopPropagation();
    const canvas = surface?.() || container.querySelector("canvas") || container;
    const rect = canvas.getBoundingClientRect();
    receive({ files: transferFiles(event.dataTransfer), kind: "drop",
      x: Math.max(0, Math.min(1, (event.clientX - rect.left) / rect.width)),
      y: Math.max(0, Math.min(1, (event.clientY - rect.top) / rect.height)) });
  });
  return {
    copy,
    cancelCopy,
    receiveCopy,
    readAndPaste,
    paste,
    text: () => lastText,
    deactivate() {
      if (composing && compositionSession) {
        queueComposition({ mode: "cancel", text: "", selectionStart: 0, selectionEnd: 0 });
      }
      resetComposition();
      deactivateNative();
      release();
    },
    edit(action) {
      if (composing) return false;
      if (action === "copy") copy();
      else if (action === "cut") copy("x");
      else if (action === "paste") void readAndPaste();
      else if (action === "selectAll") chord("a");
      else if (action === "undo") chord("z");
      else if (action === "redo") chord("Z", true);
      else return false;
      return true;
    },
    focused,
    dispose() {
      flushText();
      if (composing && compositionSession)
        queueComposition({ mode: "cancel", text: "", selectionStart: 0, selectionEnd: 0 });
      disposed = true;
      deactivateNative();
      clearTimeout(copyTimer);
      clearTimeout(caretTimer);
      release();
      listeners.forEach((remove) => remove());
      transport.setKeyboardTarget(null);
      target.remove();
      preview?.remove();
    },
  };
}
