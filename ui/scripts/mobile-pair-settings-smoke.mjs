import assert from "node:assert/strict";
import fs from "node:fs/promises";
import { fileURLToPath } from "node:url";
import { createWorkbench } from "./workbench-fixture.mjs";

const output = fileURLToPath(new URL("../../docs/test-reports/2026-11-07-paired-phone-model/", import.meta.url));
await fs.mkdir(output, { recursive: true });
let paired = true, device = null, rejectRemove = false, removals = 0;
let power = {active:true};
let holdNextStatus = false, releaseStatus;
let signalStatus, signalDelivered;
const statusHeld = new Promise(resolve => { signalStatus = resolve; });
const statusDelivered = new Promise(resolve => { signalDelivered = resolve; });
const { browser, page, errors } = await createWorkbench({
  beforeNavigate: async page => page.route("**/api/mobile-pair", async route => {
    if (route.request().method() === "GET" && holdNextStatus) {
      holdNextStatus = false;
      const snapshot = { paired, status: "", device };
      await new Promise(resolve => { releaseStatus = resolve; signalStatus(); });
      await route.fulfill({ json: snapshot });
      signalDelivered();
      return;
    }
    if (route.request().method() === "DELETE") {
      if (rejectRemove) return route.fulfill({ status: 500, contentType:"text/plain; charset=utf-8", body: "移除失败，请重试" });
      paired = false; device = null; removals++;
    }
    return route.fulfill({ json: { paired, status: "", device, keep_awake:power } });
  }),
});
async function open() {
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "远程连接", exact: true }).click();
  await page.getByRole("heading", { name: /已配对设备/ }).waitFor();
}
async function confirmRemoval() {
  await page.getByRole("button", { name: "移除", exact: true }).click();
  await page.getByRole("heading", { name: "移除配对手机？", exact: true }).waitFor();
}
try {
  await open();
  await page.getByText("已配对手机正在让主机保持唤醒，屏幕可正常熄灭。",{exact:true}).waitFor();
  power = {active:false,error:"测试：系统未允许防休眠"};
  await page.getByRole("alert").filter({hasText:"主机防休眠未生效：测试：系统未允许防休眠"}).waitFor();
  power = {active:true};
  await page.getByRole("alert").filter({hasText:"主机防休眠未生效"}).waitFor({state:"hidden"});
  await page.getByText("型号待获取，请更新手机端 Cage 后重新连接。", { exact: true }).waitFor();
  device = { platform: "android", model: "Google Pixel 9 Pro" };
  await page.getByLabel("已配对手机", { exact: true }).getByText(device.model, { exact: true }).waitFor();
  assert.equal(await page.getByLabel("已配对手机", { exact: true }).innerText(), "Google Pixel 9 Pro\nAndroid");
  await page.screenshot({ path: output + "android-model.png", fullPage: true });
  await page.reload(); await open();
  await page.getByLabel("已配对手机", { exact: true }).getByText(device.model, { exact: true }).waitFor();
  await confirmRemoval();
  await page.getByText("移除 Google Pixel 9 Pro 后，这部手机需要重新扫码才能访问工作台。", { exact: true }).waitFor();
  await page.getByRole("button", { name: "取消", exact: true }).click();
  assert.equal(removals, 0);

  device = { platform: "ios", model: "iPhone 16 Pro" };
  await page.getByLabel("已配对手机", { exact: true }).getByText(device.model, { exact: true }).waitFor();
  await page.getByLabel("已配对手机", { exact: true }).getByText("iOS", { exact: true }).waitFor();
  await page.screenshot({ path: output + "iphone-model.png", fullPage: true });
  rejectRemove = true;
  await confirmRemoval();
  await page.getByRole("button", { name: "移除手机", exact: true }).click();
  await page.getByText("移除失败，请重试", { exact: true }).waitFor();
  await page.getByLabel("已配对手机", { exact: true }).getByText(device.model, { exact: true }).waitFor();
  rejectRemove = false;
  holdNextStatus = true;
  await statusHeld;
  await confirmRemoval();
  await page.getByRole("button", { name: "移除手机", exact: true }).click();
  await page.getByRole("heading", { name: "用手机连接 Cage", exact: true }).waitFor();
  releaseStatus();
  await statusDelivered;
  await page.getByRole("heading", { name: "用手机连接 Cage", exact: true }).waitFor();
  assert.equal(await page.getByLabel("已配对手机", { exact: true }).count(), 0);
  assert.equal(removals, 1);
  assert.deepEqual(errors, []);
  console.log("Paired phone model: legacy fallback, live Android/iOS metadata, reload, cancel, failed removal, successful removal and stale polling response passed.");
} finally { await browser.close(); }

// #1902: selecting an SSH workload must not show or change the local list.
{
  const connection = "ssh-active";
  const clientContext = {
    mode: "remote", name: "工作服务器", host_id: "prod", instance_id: "a".repeat(64),
    connection_id: connection, client_platform: "darwin", server_platform: "linux",
    connection: { state: "connected", connection_id: connection, host_id: "prod" },
  };
  const requests = [];
  let devices = [{id: "remote-id", device: {platform: "ios", model: "云端测试手机"}}];
  const remote = await createWorkbench({
    clientContext,
    beforeNavigate: async page => page.route("**/api/mobile-pair", async route => {
      const req = route.request();
      requests.push([req.method(), req.headers()["x-cage-connection"], req.postDataJSON()]);
      if (req.method() === "DELETE") devices = [];
      if (req.method() === "POST") return route.fulfill({json: {
        manual: "CAGE-preview", expires: new Date(Date.now()+120000).toISOString(), devices,
        image: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=",
      }});
      return route.fulfill({ json: { devices, status: "", host: "cloud.example" } });
    }),
  });
  try {
    const {page} = remote;
    page.setDefaultTimeout(7000);
    await page.getByRole("button", { name: "设置", exact: true }).click();
    await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "远程连接", exact: true }).click();
    const panel = page.locator(".remote-link-settings");
    await panel.getByText(/cloud\.example/).waitFor();
    assert.match(await panel.innerText(), /工作服务器/);
    await panel.getByText("云端测试手机").waitFor();
    if (process.env.CAGE_PHONE_TARGET_CAPTURE) await panel.screenshot({ path: process.env.CAGE_PHONE_TARGET_CAPTURE });
    await panel.getByRole("button", {name:"配对新设备"}).click();
    await panel.getByRole("img", {name:"手机配对二维码"}).waitFor();
    await panel.getByRole("button", {name:"移除",exact:true}).click();
    await page.getByRole("button",{name:"移除手机",exact:true}).click();
    await panel.getByRole("heading",{name:"用手机连接 Cage"}).waitFor();
    assert.ok(requests.every(([,id])=>id===connection));
    assert.deepEqual(requests.filter(([method])=>method!=="GET"), [
      ["POST",connection,{relay:"",admin:""}],
      ["DELETE",connection,{id:"remote-id"}]
    ]);
    assert.deepEqual(remote.errors, []);
    console.log("PASS selected SSH host, name, scoped pairing and revocation");
  } finally { await remote.browser.close(); }
}
