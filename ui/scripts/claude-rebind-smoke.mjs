// Exercise the real account panel with isolated login and quota responses.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const { page, browser, state, errors } = await createWorkbench({
  url: process.env.CAGE_UI_URL || "http://127.0.0.1:5178",
});
const profile = {
  reset_identity: "c".repeat(64), number: 2, id: "a".repeat(24), source: "managed", label: "Work", name: "work",
  browser_profile: true, desktop_instance_id: "default", desktop_status: "ready",
  status: "changed", email: "original@example.test", organization: "organization-original",
};
const next = { id: profile.id, email: "replacement@example.test", organization: "organization-new", plan: "max", identity: "b".repeat(64) };
let replacement = next;
const changes = [];
const resets = [];
let refuse = true;
try {
  state.status.ready = state.status.vm_running = state.status.account_desktops_supported = true;
  await page.route("**/api/claude-accounts*", route => {
    const action = route.request().postDataJSON();
    if (action?.action === "prepare_rebind") {
      resets.push(action);
      if (refuse) return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "旧登录清理失败" });
      profile.status = profile.desktop_status = "signed_out";
    }
    if (action?.action === "preview_rebind") return route.fulfill({ json: next });
    if (action?.action === "rebind") {
      changes.push(action);
      replacement = undefined;
      Object.assign(profile, { email: next.email, organization: next.organization, plan: next.plan,
        status: "ready", desktop_status: "identity_conflict" });
    }
    if (action?.action === "refresh") changes.push(action);
    return route.fulfill({ json: { accounts: [profile], replacement, detection_status: "signed_out",
      scheduling: { mode: "balanced", switch_policy: "ask" } } });
  });
  const open = async () => {
    await page.reload();
    await page.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  };
  const dialog = page.getByRole("dialog", { name: "更换绑定账号" });
  const card = page.getByRole("article", { name: "#02 Work" });
  const settings = card.getByRole("button", { name: "设置", exact: true });
  const change = card.getByRole("button", { name: "更换账号", exact: true });
  // Start from an ordinary signed-in card. The new login must target the
  // existing profile, and only the later comparison dialog may commit it.
  profile.status = "ready";
  replacement = undefined;
  await open();
  assert.equal(await change.count(), 0);
  await settings.click();
  assert.ok(await change.isVisible(), "missing change-account entry in settings");
  const reset = page.getByRole("dialog", { name: /更换账号/ });
  const submit = reset.getByRole("button", { name: "清理并登录" });
  const loginRequests = [];
  page.on("request", r => {
    if (r.url().endsWith("/api/terminals") && r.method() === "POST") loginRequests.push(r.postDataJSON());
  });
  await change.click();
  await reset.getByText(/浏览器.*所有网站.*Claude Code.*Desktop.*书签.*历史.*设置/).waitFor({timeout: 3000});
  assert.ok((await reset.innerText()).includes(profile.email));
  await reset.getByRole("button", {name:"取消"}).click();
  assert.deepEqual(resets, []);
  assert.deepEqual(loginRequests, []);
  await change.click();
  await submit.click();
  await reset.getByRole("alert").filter({hasText:"旧登录清理失败"}).waitFor({timeout:4000});
  assert.deepEqual(loginRequests, []);
  refuse = false;
  const login = page.waitForRequest(r => r.url().endsWith("/api/terminals") && r.method() === "POST");
  await submit.click();
  assert.deepEqual(resets, Array(2).fill({action: "prepare_rebind", id: profile.id, identity: profile.reset_identity}));
  assert.deepEqual((await login).postDataJSON(), {kind: "claude-login", background_login: true, claude_account_id: profile.id});
  assert.deepEqual(changes, []);
  state.terminals = [];
  profile.status = "changed";
  replacement = next;
  await open();
  await dialog.getByText(next.email).waitFor();
  const include = dialog.getByRole("checkbox", { name: "带入原 Desktop 的本地 Code 会话" });
  assert.ok(await include.isChecked({timeout:3000}));
  await dialog.getByText(profile.email).waitFor();
  await dialog.getByText(/对话历史会发送给新账号/).waitFor();
  if (process.env.REBIND_SCREENSHOT) await page.screenshot({ path: process.env.REBIND_SCREENSHOT, animations: "disabled" });
  await include.uncheck();
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  assert.deepEqual(changes, []);
  await page.getByRole("button", { name: "隐藏 Claude 账号名和邮箱" }).click();
  await card.waitFor({ state: "hidden" });
  assert.ok(!(await page.locator("body").innerText()).includes("@example.test"));
  await page.getByRole("button", { name: "隐藏 Claude 账号名和邮箱" }).click();
  // A previously completed OAuth login survives controller restart without a preview.
  replacement = undefined;
  await open();
  await card.getByRole("button", { name: "更换绑定账号" }).click();
  await dialog.getByText(next.email).waitFor();
  await dialog.getByRole("button", { name: "取消", exact: true }).click();
  await settings.click();
  await change.click();
  await reset.getByRole("button", {name:"取消"}).click();
  assert.equal(resets.length, 2);
  assert.equal(loginRequests.length, 1);
  await settings.click();
  await card.getByRole("button", { name: "更换绑定账号" }).click();
  await dialog.getByText(next.email).waitFor();
  assert.deepEqual(changes, []);
  assert.ok(await include.isChecked());
  await dialog.getByRole("button", { name: "确认更换" }).click();
  const guide = page.getByRole("dialog", {name:"登录原 Desktop"});
  await guide.getByText(next.email).waitFor({timeout:5000});
  await guide.getByRole("button", { name: "稍后" }).click();
  await settings.click();
  await card.getByText(next.email, { exact: true }).waitFor();
  await card.getByText(next.email + " · " + next.organization, { exact: true }).waitFor();
  await card.getByText(/请在 Desktop 中登录当前绑定的账号/).waitFor();
  await card.getByRole("button", { name: "重新授权 Code" }).waitFor();
  assert.deepEqual(changes, [{ action: "rebind", id: profile.id, identity: next.identity, import_desktop_history: true }, { action: "refresh", id: profile.id }]);
  const original = { id: "default", account_id: profile.id, label: "Work", generation: 21, running: true };
  const requests = [];
  await page.route("**/api/desktop-instances", route => {
    if (route.request().method() === "POST") requests.push("created");
    return route.fulfill({ json: { supported: true, instances: [original], accounts: [profile] } });
  });
  await page.route("**/api/claude-desktop**", route => route.fulfill({ json: {installed:true, running:true} }));
  await page.route("**/api/desktop-instances/reopen-imported", route => {
    requests.push(route.request().postDataJSON());
    original.generation++;
    delete original.imported_sessions;
    return route.fulfill({ json: {running:false} });
  });
  const again = async () => {
    Object.assign(profile, { status:"changed", email:"original@example.test", organization:"organization-original" });
    replacement = next;
    await open();
    await include.waitFor();
  };
  await again();
  await include.uncheck();
  await dialog.getByRole("button", {name:"确认更换"}).click();
  await guide.getByRole("button", {name:"稍后"}).click();
  assert.equal(changes.filter(x=>x.action==="rebind").at(-1).import_desktop_history, false);
  await again();
  await dialog.getByRole("button", {name:"确认更换"}).click();
  await guide.getByRole("button", {name:"打开 Desktop"}).click();
  await guide.waitFor({ state:"hidden" });
  original.imported_sessions = 57;
  state.status.desktop_catalog_revision = 42;
  const done = page.getByRole("dialog", {name:"已导入 57 条本地 Code 会话"});
  await done.waitFor({timeout:12000});
  assert.deepEqual(requests, []);
  await done.getByRole("button", {name:"稍后"}).click();
  await done.waitFor({state:"hidden",timeout:5000});
  assert.deepEqual(requests, [], "deferring must leave the running Desktop untouched");
  // A later import in a different window can still be reopened explicitly.
  original.generation++;
  state.status.desktop_catalog_revision++;
  await done.waitFor({timeout:12000});
  assert.deepEqual(requests, []);
  await done.getByRole("button", {name:"重新打开 Desktop"}).click();
  await done.waitFor({state:"hidden",timeout:5000});
  assert.deepEqual(requests, [{id:"default",account_id:profile.id,generation:22}]);
  assert.deepEqual(errors, []);
  console.log("Claude rebind panel passed");
} finally {
  await browser.close();
}
