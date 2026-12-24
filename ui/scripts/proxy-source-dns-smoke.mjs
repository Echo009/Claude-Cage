// Exercise the real editor with a redacted source. No resolver is contacted.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const { browser, page, state, errors } = await createWorkbench({ viewport: { width: 1120, height: 800 } });
try {
  page.setDefaultTimeout(7000);
  const source = {
    id: "source", name: "测试来源", remote: true, host: "sub.example.test", interval_hours: 24,
    nodes: [{ id: "first", name: "测试节点", type: "socks5" }], updated_at: new Date().toISOString(),
    node_dns_mode: "source", source_node_dns_hosts: ["upstream.example.test"], can_keep_node_dns: true,
  };
  const edits = [];
  await page.route("**/api/proxy", route => route.fulfill({
    json: { active: false, port: 17896, core_available: true, sources: [source] },
  }));
  await page.route("**/api/proxy/edit", route => {
    const input = route.request().postDataJSON();
    edits.push(input);
    if (input.node_dns_mode) {
      source.node_dns_mode = input.node_dns_mode;
      source.can_keep_node_dns = input.node_dns_mode === "source";
      source.node_dns_hosts = source.can_keep_node_dns ? source.source_node_dns_hosts : ["dns.example.test"];
    }
    state.status.job = { id: "edit-" + edits.length, running: false };
    return route.fulfill({ json: state.status.job });
  });
  const button = name => page.getByRole("button", { name, exact: true });
  await page.getByRole("button", { name: /^设置/ }).click();
  await button("网络与代理").click();
  await page.getByRole("tab", { name: "订阅", exact: true }).click();
  const open = button("编辑 测试来源");
  await open.click();
  const mode = page.getByRole("combobox", { name: "节点 DNS", exact: true });
  const save = button("保存来源");
  const list = page.getByRole("listbox", { name: "节点 DNS选项" });
  const field = page.getByRole("textbox", { name: /HTTPS DoH/ });
  const positions = () => Promise.all([mode.boundingBox(), save.boundingBox()]);
  await mode.scrollIntoViewIfNeeded();
  await mode.focus();
  const before = await positions();
  await mode.press("Enter");
  await list.waitFor();
  assert.deepEqual(await positions(), before);
  assert.equal(await list.getByRole("option", { selected: true }).innerText(), "跟随来源");
  const box = await list.boundingBox();
  assert(box.y >= 0 && box.y + box.height <= page.viewportSize().height);
  await mode.press("Escape");
  await list.waitFor({ state: "hidden" });
  assert.deepEqual(await positions(), before);
  assert(await mode.evaluate(node => document.activeElement === node));
  const select = async key => {
    await mode.press("Enter");
    await mode.press(key);
    await mode.press("Enter");
    await list.waitFor({ state: "hidden" });
    assert(await mode.evaluate(node => document.activeElement === node));
  };
  await select("End");
  assert(await save.isDisabled());
  const endpoint = "https://dns.example.test/only-here?access=sample";
  await field.fill(endpoint);
  await select("Home");
  assert.equal(await field.count(), 0);
  await select("End");
  assert.equal(await field.inputValue(), endpoint);
  const submit = async () => {
    await save.click();
    await mode.waitFor({ state: "hidden" });
    return edits.at(-1);
  };
  const manual = await submit();
  assert.equal(manual.node_dns_mode, "custom");
  assert.deepEqual(manual.node_dns, [endpoint]);
  await open.click();
  await field.waitFor();
  assert.equal(await field.inputValue(), "");
  assert(!(await page.content()).includes("only-here"));
  await page.getByRole("textbox", { name: "来源名称", exact: true }).fill("改名");
  const rename = await submit();
  assert(!("node_dns_mode" in rename || "node_dns" in rename));
  await open.click();
  await select("Home");
  const follow = await submit();
  assert.equal(follow.node_dns_mode, "source");
  assert(!("node_dns" in follow));
  assert.deepEqual(errors, []);
  console.log("PASS source DNS selection, popup bounds, focus, retained draft, redacted edit, metadata and reset");
} finally {
  await browser.close();
}
