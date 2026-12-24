import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const [platform, navigatorPlatform, key] of [
  ["darwin", "MacIntel", "Meta"], ["windows", "Win32", "Control"], ["linux", "Linux x86_64", "Control"],
]) {
  const projects = ["/projects/alpha", "/projects/beta"];
  const entries = Array.from({ length: 10 }, (_, i) => ({
    workspace: projects[i % 2], id: "tab" + i, generation: i + 1, title: "任务 " + i, kind: "shell",
  }));
  const session = { id: "conversation", title: "准备说明", workspace: projects[1], updated_at: "2026-11-11T12:00:00Z" };
  Object.assign(entries[1], { kind: "claude", cli_session_id: session.id, title: session.title });
  const archive = [], stops = [], dismissed = [];
  let opens = 0;
  const { browser, page, state, errors } = await createWorkbench({
    url: process.env.CAGE_UI_URL,
    clientContext: { mode: "local", connection_id: "local", client_platform: platform, server_platform: platform, connection: { state:"disconnected" } },
    beforeNavigate: async (page, state) => {
      await page.addInitScript(value => Object.defineProperty(navigator, "platform", { value }), navigatorPlatform);
      Object.assign(state.status, { ready: true, vm_running: true, projects, workspace: projects[0] });
      state.settings.workspace = projects[0];
      state.terminals = entries.slice().reverse(); // A controller snapshot need not be ordered.
      await page.route("**/api/cli/sessions", route => route.fulfill({ json: { sessions: [session] } }));
      await page.route("**/api/cli/sessions/*/archive", route => {
        archive.push(route.request().url());
        return route.fulfill({ json: {} });
      });
      await page.route("**/api/cli/sessions/*/open", route => {
        opens++;
        state.terminals.push({ ...entries[1], id: "resumed", generation: 15, closed: false });
        return route.fulfill({ json: { desktop_terminal_id: "resumed" } });
      });
      await page.route("**/api/terminals/stop-running", route => {
        const [target] = route.request().postDataJSON().terminals;
        stops.push(target);
        const tab = state.terminals.find(t => t.id === target.id && t.generation === target.generation);
        if (tab) tab.closed = true;
        return route.fulfill({ json: tab ? { stopped:[target.id] } : { skipped:[target.id] } });
      });
      await page.route("**/api/terminals/dismiss-ended", route => {
        const [target] = route.request().postDataJSON().terminals;
        dismissed.push(target);
        const tab = state.terminals.find(t => t.id === target.id && t.generation === target.generation && t.closed);
        state.terminals = state.terminals.filter(t => t !== tab);
        return route.fulfill({ json: tab ? { dismissed:[tab.id] } : { kept:[target.id] } });
      });
    },
  });
  try {
    page.setDefaultTimeout(5500);
    const sidebar = page.getByRole("complementary", {name:"项目与终端"});
    await sidebar.getByRole("tab", {name:"任务 0", exact:true}).click();
    const strip = page.getByRole("tablist", {name:"终端", exact:true});
    const active = index => strip.getByRole("tab", {selected:true, name:projects[index % 2].split("/").at(-1) + " · " + entries[index].title, exact:true});
    const pane = id => page.locator('[data-terminal-pane="terminal:' + id + '"][data-focused="true"]:visible');
    await pane("tab0").waitFor();
    await page.keyboard.press(key + "+2");
    await pane("tab1").waitFor();
    await active(1).waitFor();
    assert.equal(await strip.getByRole("tab").count(), 10);
    await page.keyboard.press(key + "+9");
    await active(8).waitFor();
    if (key === "Control") {
      await page.keyboard.press("Control+Tab");
      await active(9).waitFor();
      await page.keyboard.press("Control+Tab");
      await active(0).waitFor();
    }
    await strip.getByRole("tab").nth(1).click();
    await active(1).waitFor();
    const more = sidebar.getByRole("group", { name:"准备说明 的操作" }).locator('[aria-haspopup="menu"]');
    await sidebar.getByRole("tab",{name:"准备说明"}).hover();
    await more.click();
    await page.getByRole("menuitem",{name:"归档",exact:true}).waitFor();
    await page.getByRole("menuitem",{name:"关闭终端"}).click();
    const dialog = page.getByRole("dialog", {name:"关闭这个终端会话？"});
    await dialog.getByRole("button",{name:"取消",exact:true}).click();
    assert.equal(stops.length, 0);
    await pane("tab1").getByRole("button",{name:"关闭当前标签"}).click();
    await dialog.getByRole("button",{name:"关闭终端",exact:true}).click();
    await active(2).waitFor();
    assert.deepEqual(stops, [{id:"tab1", generation:2}]);
    assert.deepEqual(dismissed, stops);
    assert.deepEqual(archive, []);
    assert.equal(await strip.getByRole("tab").count(), 9);
    await sidebar.getByRole("button",{name:"准备说明",exact:true}).click();
    await pane("resumed").waitFor();
    assert.equal(opens, 1);
    assert.equal(await strip.getByRole("tab").count(), 10);
    // A login can be replaced under the same ID while a confirmation is open.
    if (process.env.CAGE_TEST_CAPTURE) await page.screenshot({path:process.env.CAGE_TEST_CAPTURE+"-wide-"+platform+".png"});
    await page.keyboard.press(key === "Meta" ? "Meta+w" : "Control+Shift+w");
    await dialog.waitFor();
    Object.assign(state.terminals.at(-1), {generation:16, title:"替换后的会话"});
    await dialog.getByRole("button",{name:"关闭终端",exact:true}).click();
    await strip.getByRole("tab", {name:/替换后的会话/,selected:true}).waitFor();
    assert.deepEqual(stops.at(-1),{id:"resumed",generation:15});
    assert.equal(dismissed.length,1);
    assert.deepEqual(archive,[]);
    await page.setViewportSize({width:375,height:760});
    await page.keyboard.press(key + "+1");
    await active(0).waitFor();
    const row = await strip.boundingBox();
    await page.mouse.move(row.x + row.width / 2, row.y + row.height / 2);
    const beforeScroll = await strip.evaluate(node => node.scrollLeft);
    await page.mouse.wheel(0, 240);
    await page.waitForFunction(({list, initial}) => list.scrollLeft > initial, {list:await strip.elementHandle(), initial:beforeScroll});
    assert.equal(await active(0).count(), 1, "scrolling a strip must not switch terminals");
    await active(0).press("ArrowRight");
    await active(2).waitFor();
    const bounds = await strip.boundingBox(), tab = await active(2).boundingBox();
    assert.ok(tab.width > 64 && tab.x >= bounds.x - 1 && tab.x + tab.width <= bounds.x + bounds.width + 1);
    assert.ok(await active(2).evaluate(node => {
      const { x, y, width, height } = node.getBoundingClientRect();
      return document.documentElement.scrollWidth <= innerWidth && node.contains(document.elementFromPoint(x+width/2,y+height/2));
    }), "the narrow sidebar must not cover the selected terminal tab");
    if (process.env.CAGE_TEST_CAPTURE) await page.screenshot({path:process.env.CAGE_TEST_CAPTURE + "-" + platform + ".png"});
    assert.deepEqual(errors,[]);
    console.log("PASS",platform,"cross-project order, next tab, close, resume, replacement, narrow viewport");
  } finally { await browser.close(); }
}
