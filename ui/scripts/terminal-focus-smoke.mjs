import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

let showB;
const delayed = new Promise(resolve => { showB = resolve; });
const { browser, page, state, errors } = await createWorkbench({
  mockWebSockets: false,
  beforeNavigate: page => page.routeWebSocket("**/api/**", socket => {
    if (!socket.url().includes("/terminals/")) return socket.close();
    const id = socket.url().split("/terminals/")[1].split("/")[0];
    socket.onMessage(message => {
      const { type, data } = JSON.parse(message);
      if (type !== "input") return;
      received.push([id, data]);
      socket.send(Buffer.from("\r\necho-" + data));
    });
    const show = () => socket.send(Buffer.from("> 草稿 " + id));
    if (id === "B") {
      void delayed.then(() => {
        socket.send(JSON.stringify({ type: "cli-startup", pending: false }));
        show();
      });
    } else show();
  }),
});
const row = id => page.locator(".workspace-sidebar").getByRole("tab", { name: "终端 " + id, exact: true });
const view = page.locator('[data-terminal-pane][data-focused="true"] .terminal-view:visible');
const input = view.locator(".xterm-helper-textarea");
const focused = locator => locator.evaluate(node => document.activeElement === node);
const received = [];
const type = async (id, key) => {
  assert.ok(await focused(input), "terminal " + id + " did not take keyboard focus");
  await page.keyboard.press(key);
  await view.locator(".xterm-rows").getByText("echo-" + key).first().waitFor({ timeout: 3000 });
  assert.deepEqual(received.splice(0), [[id, key]]);
};
try {
  state.status.ready = state.status.vm_running = true;
  const workspace = state.settings.workspace;
  state.terminals = [
    { id: "A", workspace, title: "终端 A", kind: "claude" },
    { id: "B", workspace, title: "终端 B", kind: "claude", cli_session_id: "delayed" },
  ];

  await row("A").click();
  await view.locator(".xterm-rows").getByText(/草稿 A/).first().waitFor();
  await type("A", "1");
  await row("A").click();
  await type("A", "2");
  const bounds = await view.boundingBox();
  await view.click({ position: { x: 60, y: Math.floor(bounds.height) - 5 } });
  await type("A", "3");
  // Activating the accessible input need not generate a pointerdown.
  await input.evaluate(node => { node.blur(); node.click(); });
  await type("A", "7");
  assert.match(await view.locator(".xterm-rows").textContent(), /草稿 A/);

  // A slow connection must not steal focus from row navigation or rename.
  await row("A").focus();
  await page.keyboard.press("ArrowDown");
  await view.getByText("正在准备 Claude 会话…", { exact: true }).waitFor();
  await page.keyboard.press("F2");
  const field = page.getByRole("dialog", { name: "重命名标签" }).getByLabel("标签名称");
  await field.waitFor();
  showB();
  await view.locator(".xterm-rows").getByText(/草稿 B/).first().waitFor();
  assert.ok(await focused(field));
  await page.keyboard.press("Escape");
  await field.waitFor({ state: "hidden" });
  assert.ok(await focused(row("B")));
  await page.keyboard.press("Enter");
  await type("B", "8");

  // Two running panes must route each keystroke to the one the user chose.
  const from = await row("A").boundingBox();
  const target = await view.boundingBox();
  await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(target.x + 40, target.y + target.height / 2, { steps: 8 });
  await page.locator(".split-drop.split-left").waitFor({ timeout: 3000 });
  await page.mouse.up();
  await page.locator(".terminal-divider-x").waitFor({ timeout: 3000 });
  await page.locator('[data-terminal-pane="terminal:A"] .xterm-rows').getByText(/草稿 A/).first().waitFor();
  await row("B").click();
  await type("B", "5");
  await page.locator('[data-terminal-pane="terminal:A"] .terminal-view').click({ position: { x: 4, y: 50 } });
  await type("A", "6");
  assert.deepEqual(errors, []);
  console.log("PASS: terminal activation, padding, accessible input, delayed connection during rename and split panes");
} finally {
  await browser.close();
}
