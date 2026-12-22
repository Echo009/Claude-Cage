export async function copyGuestText({ request, sendCopy, valid }) {
  const before = await request({ phase: "prepare" });
  if (!valid() || typeof before.revision !== "number" || typeof before.session !== "string") throw new Error("复制窗口已变化，请重新选择文本。");
  await sendCopy();
  if (!valid()) throw new Error("复制窗口已变化，请重新选择文本。");
  const result = await request({ phase: "read", revision: before.revision, session: before.session });
  if (!valid() || result.session !== before.session || result.revision === before.revision || typeof result.text !== "string") {
    throw new Error("未收到新的选中文本，请重新选择后复制。");
  }
  return { text: result.text };
}

// A guest whose clipboard service keeps failing, for example while its
// components wait for an update, must not be hit every 1.5 seconds.
export const clipboardReconnectDelay = failures => Math.min(1500 * 2 ** Math.max(0, failures), 30000);

// One connection owns clipboard synchronization for the workbench window,
// including while its remote canvas is hidden or the window is unfocused.
export function shareClipboard({ connect, native, onStatus, setActive, interval = 300, schedule = setTimeout, isVisible = () => true }) {
  let socket, timer, retry, disposed = false, revision, generation = 0, guestReady = false, guestSession, failures = 0;
  let visible = Boolean(isVisible());
  let polling, writes = Promise.resolve(), lastPayload = "", serial = 0, errorShown = false, acknowledgedRevision;
  // A host copy that was read but never reached the guest. The native side
  // may already count it as seen, so the next read asks for it in full.
  let undelivered = false;
  let sessionGeneration = 0, deferredFiles, localOnlyRevision;
  let sessionController = new AbortController();
  const acknowledgements = new Map();
  const fileReferences = new Map();
  const retainFiles = value => {
    const id = value?.files;
    if (typeof id !== "string") return () => {};
    fileReferences.set(id, (fileReferences.get(id) || 0) + 1);
    return () => {
      const remaining = fileReferences.get(id) - 1;
      if (remaining) { fileReferences.set(id, remaining); return; }
      fileReferences.delete(id);
      void native("clipboardSyncRelease", { files: id }).catch(() => {});
    };
  };
  const disconnected = () => new Error("剪贴板连接已变化，请确认客机已连接后重新粘贴。");
  const invalidateSession = () => {
    generation++; sessionGeneration++;
    sessionController.abort(); sessionController = new AbortController();
    guestReady = false; revision = undefined; acknowledgedRevision = undefined; deferredFiles = undefined; localOnlyRevision = undefined; lastPayload = "";
    polling = undefined; writes = Promise.resolve();
    for (const pending of acknowledgements.values()) pending.reject();
    acknowledgements.clear();
    setActive(false);
    void native("clipboardSyncCancel").catch(() => {});
  };
  const requireSession = signal => {
    if (disposed || signal.aborted || !guestReady || socket?.readyState !== 1) throw disconnected();
  };
  const waitForSession = (work, signal) => new Promise((resolve, reject) => {
    const abort = () => { signal.removeEventListener("abort", abort); reject(disconnected()); };
    Promise.resolve(work).then(resolve, reject).finally(() => signal.removeEventListener("abort", abort));
    if (signal.aborted) abort();
    else signal.addEventListener("abort", abort, { once: true });
  });
  const warn = () => { if (!disposed && !errorShown) { errorShown = true; onStatus("剪贴板共享暂未完成。请检查文件和大小；若格式无法安全清理，可在设置→通用中明确允许原样传递，元数据可能保留。"); } };
  const send = (connection, content) => new Promise((resolve, reject) => {
    const id = ++serial;
    const timeout = setTimeout(() => { acknowledgements.delete(id); reject(new Error("Clipboard acknowledgement timed out")); }, 8000);
    acknowledgements.set(id, { resolve: () => { clearTimeout(timeout); resolve(); }, reject: () => { clearTimeout(timeout); reject(new Error("Clipboard disconnected")); } });
    try { connection.send(JSON.stringify({ ...content, serial: id })); }
    catch { acknowledgements.get(id)?.reject(); acknowledgements.delete(id); }
  });
  const payload = value => typeof value.text === "string" ? { text: value.text }
    : typeof value.png === "string" ? { png: value.png }
      : typeof value.files === "string" ? { files: value.files } : null;
  // Host files are read only for an explicit paste. Background polling asks
  // the native shell to report a file selection without opening its files.
  const readHost = async (initial = false, explicit = false, expected) => {
    if (disposed || !guestReady || socket?.readyState !== 1) return;
    const currentSocket = socket, currentGeneration = generation, session = sessionGeneration;
    let releaseFiles = () => {};
    try {
      const current = await native("clipboardRevision");
      if (typeof current !== "number") throw new Error("Clipboard revision unavailable");
      if (disposed || !guestReady || socket !== currentSocket || session !== sessionGeneration) return;
      if (expected !== undefined && current !== expected) return "changed";
      if (!initial && current === revision && (current === acknowledgedRevision || !explicit && current === deferredFiles)) return;
      const whole = initial || revision === undefined || undelivered;
      // The input queue may outlive the selection. Bind file access inside
      // the native shell too, before it starts an upload.
      const request = explicit ? { revision: current } : { defer_files: true };
      if (whole) request.initial = true;
      const value = await native("clipboardSyncRead", request);
      // A locked host clipboard has no snapshot to acknowledge. Background
      // reads resume on the ordinary visible-window poll, without reconnecting.
      if (value?.busy === true) return "busy";
      releaseFiles = retainFiles(value);
      if (expected !== undefined && value?.revision !== expected) return "changed";
      const localOnly = value?.local_only === true;
      const deferred = !localOnly && value?.files_pending === true;
      if (deferred && explicit) throw new Error("Clipboard files were not read");
      if (!localOnly && !initial && value?.unchanged === true) {
        const finalRevision = await native("clipboardRevision");
        if (disposed || !guestReady || socket !== currentSocket || currentGeneration !== generation ||
            value.revision !== finalRevision) return;
        revision = value.revision;
        acknowledgedRevision = value.revision;
        setActive(true);
        errorShown = false;
        failures = 0;
        return;
      }
      // The guest only reports its own copies after a first host message, and
      // must not keep pasting an older selection while host files wait.
      // The first host message also starts the guest's clipboard service.
      // A private host selection must never supply that message's payload.
      const content = deferred || localOnly ? { text: "" } : payload(value);
      const finalRevision = await native("clipboardRevision");
      if (disposed || !guestReady || socket !== currentSocket || currentGeneration !== generation ||
          value.revision !== finalRevision) { undelivered = true; return; }
      revision = value.revision;
      localOnlyRevision = localOnly ? revision : undefined;
      if (!content) throw new Error("Clipboard content unavailable");
      const encoded = JSON.stringify(content);
      if (initial || localOnly || encoded !== lastPayload) await send(currentSocket, content);
      if (disposed || !guestReady || socket !== currentSocket || currentGeneration !== generation) return;
      if (deferred) deferredFiles = value.revision;
      else acknowledgedRevision = value.revision;
      lastPayload = encoded;
      undelivered = false;
      setActive(true);
      errorShown = false;
      failures = 0;
    } catch {
      if (disposed || socket !== currentSocket || session !== sessionGeneration) return;
      warn();
      setActive(false);
      revision = undefined; lastPayload = ""; undelivered = true;
      currentSocket.close();
      throw new Error("Clipboard synchronization failed");
    } finally { releaseFiles(); }
  };
  const poll = (initial = false, explicit = false, expected) => {
    if (!polling) {
      const current = readHost(initial, explicit, expected).finally(() => { if (polling === current) polling = undefined; });
      polling = current;
    }
    return polling;
  };
  const receive = (value) => {
    if (value.hello) {
      const hello = value.hello;
      const supported = hello.version === 1 && ["linux", "windows", "darwin"].includes(hello.os) &&
        typeof hello.session === "string" && hello.session.length > 0 &&
        ["text", "png", "files"].every(format => hello.formats?.includes(format));
      const previouslyReady = guestReady;
      if (previouslyReady && (guestSession !== hello.session || !supported || !hello.available)) invalidateSession();
      guestSession = hello.session;
      guestReady = supported && hello.available === true;
      if (!guestReady) setActive(false);
      if (guestReady && (!previouslyReady || revision === undefined)) void poll(true).catch(warn);
      return;
    }
    if (value.ack) {
      acknowledgements.get(value.ack)?.resolve(); acknowledgements.delete(value.ack); return;
    }
    if (value.error) { warn(); socket?.close(); return; }
    const content = payload(value), sequence = ++generation, currentSocket = socket, session = sessionGeneration;
    if (!content) return;
    const releaseFiles = retainFiles(content);
    writes = writes.then(async () => {
      if (disposed || !guestReady || socket !== currentSocket || sequence !== generation) return;
      const current = await native("clipboardRevision");
      if (disposed || !guestReady || socket !== currentSocket || sequence !== generation) return;
      if (revision === undefined || current !== revision) {
        // A newer local copy wins over an update that was already in transit.
        void poll().catch(warn);
        return;
      }
      if (JSON.stringify(content) === lastPayload) return;
      if (current === localOnlyRevision) {
        onStatus("本机路径受保护。在本机复制其他内容后恢复共享");
        return;
      }
      const result = await native("clipboardSyncWrite", { ...content, revision });
      if (disposed || socket !== currentSocket || session !== sessionGeneration) return;
      if (result.superseded) { void poll().catch(warn); return; }
      revision = result.revision;
      acknowledgedRevision = result.revision;
      lastPayload = JSON.stringify(content);
      onStatus(content.files ? "文件已复制到本机，可在本机粘贴" : "已复制到本机");
    }).catch(() => {
      if (session === sessionGeneration) warn();
    }).finally(releaseFiles);
  };
  const startTimer = () => {
    if (disposed || timer !== undefined || !visible || socket?.readyState !== 1) return;
    timer = setInterval(() => void poll().catch(warn), interval);
  };
  const stopTimer = () => {
    if (timer !== undefined) { clearInterval(timer); timer = undefined; }
  };
  const open = () => {
    if (disposed) return;
    revision = undefined; deferredFiles = undefined; lastPayload = ""; guestReady = false;
    socket = connect();
    const connection = socket;
    socket.onopen = () => {
      if (disposed || socket !== connection) return;
      startTimer();
    };
    socket.onmessage = event => {
      if (disposed || socket !== connection) return;
      try { receive(JSON.parse(event.data)); } catch { /* Invalid transport data is not a clipboard change. */ }
    };
    socket.onclose = () => {
      if (disposed || socket !== connection) return;
      invalidateSession(); stopTimer();
      retry = schedule(open, clipboardReconnectDelay(failures++));
    };
    socket.onerror = () => { /* onclose owns reconnects. */ };
  };
  open();
  return { poll, setVisible(next) {
    visible = Boolean(next);
    if (visible) {
      startTimer();
      if (!disposed && guestReady && socket?.readyState === 1) void poll().catch(warn);
    } else {
      stopTimer();
    }
  }, async sync(expectedRevision) {
    const signal = sessionController.signal;
    requireSession(signal);
    // Bound retries for a changing clipboard without timing out a single
    // large file transfer or bypassing the guest acknowledgement.
    const deadline = performance.now() + 2000;
    for (let attempt = 0; attempt < 50; attempt++) {
      if (attempt && (!visible || performance.now() >= deadline)) break;
      const result = await waitForSession(poll(false, true, expectedRevision), signal);
      if (result === "changed") throw new Error("剪贴板内容已更改，请重新粘贴");
      if (result === "busy") {
        await waitForSession(new Promise(resolve => setTimeout(resolve, 40)), signal);
        continue;
      }
      if (localOnlyRevision !== undefined && revision === localOnlyRevision)
        throw new Error("本机路径仅可在本机粘贴");
      const pendingWrites = writes;
      await waitForSession(pendingWrites, signal);
      const sequence = generation;
      const current = await waitForSession(native("clipboardRevision"), signal);
      requireSession(signal);
      if (typeof current !== "number") throw new Error("无法确认当前剪贴板版本，请重新粘贴。");
      if (expectedRevision !== undefined && current !== expectedRevision) throw new Error("剪贴板内容已更改，请重新粘贴");
      if (current === acknowledgedRevision && sequence === generation && pendingWrites === writes) return;
    }
    throw new Error("剪贴板尚未同步，请重新复制后重试");
  }, dispose() {
    disposed = true; invalidateSession(); stopTimer(); clearTimeout(retry);
    socket?.close();
  } };
}
