import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a/e8AAAAASUVORK5CYII=";
for (const platform of ["MacIntel", "Win32", "Linux x86_64"]) {
  const inputs = [], images = [];
  let clipboard = { png }, reads = 0, release, fail = false;
  const { page, browser, state, errors } = await createWorkbench({
    mockWebSockets: false,
    beforeNavigate: async page => {
      await page.routeWebSocket("**/api/**", socket => {
        if (!socket.url().includes("/terminals/")) return socket.close();
        socket.onMessage(message => { const value = JSON.parse(message); if (value.type === "input") inputs.push(value.data); });
        socket.send(JSON.stringify({ type: "cli-startup", pending: false }));
        const label = socket.url().includes("claude-image") ? "Claude image paste" : "Shell ready";
        socket.send(Buffer.from(`\x1b[?2004h${label}\r\n> `));
      });
      await page.addInitScript(platform => {
        Object.defineProperty(navigator, "platform", { value: platform });
      }, platform);
      await page.route("**/api/claude-accounts*", route => route.fulfill({ json: {
        accounts: [{ id: "work", label: "work", status: "ready", enabled: true }],
        default_account: "work",
      } }));
    },
    nativeRequest: request => {
      if (request.action === "clipboardReadContent") { reads++; return clipboard; }
    },
  });
  const wait = async predicate => {
    const deadline = Date.now() + 5000;
    while (!predicate() && Date.now() < deadline) await new Promise(resolve => setTimeout(resolve, 10));
    assert.ok(predicate(), "terminal paste did not finish");
  };
  try {
    await page.route("**/api/terminals", route => {
      if (route.request().method() !== "POST") return route.fallback();
      const terminal = { id: "claude-image", kind: "claude", cli_session_id: "fixture-cli", cli_starting: false, title: "Claude 1", workspace: state.settings.workspace };
      state.terminals = [terminal];
      return route.fulfill({ json: terminal });
    });
    await page.route("**/api/input/paste/start", route => route.fulfill({ json: { available: true, context: "claude-image" } }));
    await page.route("**/api/input/image", async route => {
      images.push(route.request().postDataJSON());
      await new Promise(resolve => { release = resolve; });
      await route.fulfill(fail ? { status: 502, contentType: "text/plain", body: "测试：图片传递失败" }
        : { json: { path: "/guest/attachments/image-test.png" } });
    });
    await page.getByRole("button", { name: "启动 Cage 环境", exact: true }).click();
    await page.getByRole("button", { name: "新建终端", exact: true }).first().click();
    await page.getByRole("menuitem", { name: /Claude/ }).first().click();
    await page.getByRole("button", { name: "创建 Claude Code 终端", exact: true }).click();
    await page.waitForFunction(() => document.querySelector(".xterm-rows")?.textContent.includes("Claude"));
    await page.locator(".xterm-helper-textarea").focus();
    const expected = "\x1b[200~'/guest/attachments/image-test.png' \x1b[201~";
    let expectedInput = "";
    const expectInput = async bytes => {
      expectedInput += bytes;
      await wait(() => inputs.join("").length >= expectedInput.length);
      assert.equal(inputs.join(""), expectedInput);
    };
    // Claude's Ctrl+V reads the host image; Enter waits for its guest path.
    await page.keyboard.press("Control+v");
    await wait(() => images.length === 1);
    await page.keyboard.press("Enter");
    assert.deepEqual(inputs, []);
    release();
    await expectInput(expected + "\r");
    assert.equal(images[0].png, png);
    assert.equal(images[0].target, "terminal");
    assert.equal(images[0].id, "claude-image");

    await page.keyboard.press(platform === "MacIntel" ? "Meta+v" : "Control+Shift+V");
    await wait(() => images.length === 2);
    release();
    await expectInput(expected);
    assert.equal(reads, 2);

    // The desktop Edit > Paste action shares the same image path.
    assert.equal(await page.evaluate(() => window.cageEditAction("paste")), true);
    await wait(() => images.length === 3);
    release();
    await expectInput(expected);

    fail = true;
    await page.keyboard.press("Control+v");
    await wait(() => images.length === 4);
    await page.keyboard.press("Enter");
    release();
    await page.getByText("测试：图片传递失败", { exact: true }).waitFor();
    assert.equal(inputs.join(""), expectedInput, "a failed image must cancel its queued Enter");
    fail = false;
    clipboard = { text: "paste after failure" };
    await page.keyboard.press("Control+v");
    await expectInput("\x1b[200~paste after failure\x1b[201~");
    // Direct browser access has no desktop bridge. Use a real Blob and
    // canvas conversion without reading the test machine's clipboard.
    await page.evaluate(png => {
      delete window.webkit.messageHandlers.cage;
      delete window.cageNativeBridge;
      window.browserClipboard = "png";
      Object.defineProperty(navigator, "clipboard", { configurable: true, value: {
        async read() {
          const kind = window.browserClipboard;
          if (kind === "denied") throw new DOMException("clipboard test denied", "NotAllowedError");
          const type = kind === "png" ? "image/png" : "text/plain";
          return [{ types: [type], getType: async () => new Blob([
            kind === "png" ? Uint8Array.from(atob(png), c => c.charCodeAt(0)) : kind,
          ], { type }) }];
        },
      } });
    }, png);
    const before = inputs.join("");
    await page.keyboard.press("Control+v");
    await wait(() => images.length === 5 || inputs.join("") !== before);
    assert.equal(inputs.join(""), before, "browser Ctrl+V reached the CLI as a control byte");
    assert.equal(images[4].target, "terminal");
    assert.equal(images[4].id, "claude-image");
    assert.equal(Buffer.from(images[4].png, "base64").subarray(1, 4).toString(), "PNG");
    await page.keyboard.press("Enter");
    release();
    await expectInput(expected + "\r");
    await page.evaluate(() => { window.browserClipboard = "denied"; });
    await page.keyboard.press("Control+v");
    await page.getByText(/浏览器未允许读取剪贴板/).waitFor({ timeout: 3000 });
    await page.evaluate(() => { window.browserClipboard = "clipboard text"; });
    await page.keyboard.press("Control+v");
    await expectInput("\x1b[200~clipboard text\x1b[201~");
    // Without the async API, let the browser supply the paste event.
    await page.evaluate(() => {
      Object.defineProperty(navigator, "clipboard", { value: undefined });
      const field = document.activeElement;
      const key = new KeyboardEvent("keydown", { key: "v", code: "KeyV", ctrlKey: true, bubbles: true, cancelable: true });
      field.dispatchEvent(key);
      if (key.defaultPrevented) throw new Error("browser paste shortcut was blocked");
      const data = new DataTransfer();
      data.setData("text/plain", "text from paste event");
      const event = new Event("paste", { bubbles: true, cancelable: true });
      Object.defineProperty(event, "clipboardData", { value: data });
      field.dispatchEvent(event);
    });
    await expectInput("\x1b[200~text from paste event\x1b[201~");

    // Ordinary shells keep their own Ctrl+V (quoted insert).
    await page.unroute("**/api/terminals");
    await page.getByRole("button", { name: /^在 .* 新建终端$/ }).first().click();
    await page.getByRole("menuitem", { name: "普通终端", exact: true }).click();
    await page.locator(".terminal-view:visible .xterm-rows").getByText(/Shell ready/).waitFor({ timeout: 4000 });
    await page.locator(".terminal-view:visible .xterm-helper-textarea").focus();
    await page.keyboard.press("Control+v");
    await expectInput("\x16");
    assert.equal(images.length, 5);
    assert.deepEqual(errors, []);
    console.log(`${platform}: native and browser Ctrl+V, primary paste, Edit > Paste, image/Enter ordering and failure recovery passed`);
  } catch (error) {
    console.error({ platform, reads, inputs, images: images.length, terminals: state.terminals,
      recentRequests: state.requests.slice(-8), screen: await page.locator(".terminal-view").allTextContents(), errors });
    throw error;
  } finally { await browser.close(); }
}
