import assert from "node:assert/strict";
import { createWorkbench, importViewBase } from "./workbench-fixture.mjs";

const host = {
  id: "trusted",
  name: "测试服务器",
  user: "demo",
  host: "server.example",
  port: 22,
  auth: { kind: "agent" },
};
const account = {
  id: "a".repeat(24),
  number: 7,
  label: "工作账号",
  email: "demo@example.org",
};
const connection = {
  state: "connected",
  connection_id: "verified",
  host_id: host.id,
  manifest: { capabilities: { ssh_import: true, remote_plugins: true } },
};
const client = {
  mode: "local",
  desktop_gateway: true,
  connection_id: "local-view",
  client_platform: "darwin",
  server_platform: "darwin",
  connection: { state: "connected" },
};
let sent = 0;
let departingReads = 0;
let remotePage = false;
const { page, browser, errors } = await createWorkbench({
  clientContext: client,
  waitForReady: false,
  beforeNavigate: async (page, state) => {
    page.on("framenavigated", frame => {
      if (frame === page.mainFrame() && client.mode === "remote") remotePage = true;
    });
    Object.assign(state.status, {
      local_vm_storage: true,
      ready: true,
      vm_running: true,
      network_open: true,
    });
    await page.route("**/api/claude-accounts*", (route) =>
      route.fulfill({ json: { accounts: [account] } }),
    );
    await page.route("**/api/host-tools", (route) =>
      route.fulfill({
        json: {
          enabled: true,
          available: true,
          plugins: [
            {
              name: "environment-import",
              display_name: "容器迁移",
              enabled: true,
              supported: true,
              kind: "host",
              contributes: {
                views: [
                  {
                    id: "importer",
                    title: "容器迁移",
                    url: importViewBase + "index.html",
                  },
                ],
              },
            },
          ],
          catalog: [],
          entries: [],
        },
      }),
    );
    await page.route("**" + importViewBase + "index.html", (route) =>
      route.fulfill({ contentType: "text/html", body: "<h1>容器迁移</h1>" }),
    );
    const id = "c".repeat(24);
    await page.route("**/api/proxy**", (route) =>
      route.fulfill({
        json: {
          selected: id,
          route_hops: [{ node_id: id }],
          route: [],
          active: true,
          running: true,
          core_available: true,
          network_open: true,
          state: "ready",
          port: 17896,
          sources: [
            {
              id: "existing",
              name: "服务器线路",
              nodes: [{ id, name: "已有出口", type: "socks5" }],
            },
          ],
        },
      }),
    );
    await page.route("**/api/client/hosts", (route) =>
      route.fulfill({ json: { hosts: [host] } }),
    );
    await page.route("**/api/client/local-status", (route) => {
      if (client.mode === "remote" && !remotePage) departingReads++;
      return route.fulfill({
        json: { known: true, service_running: true, running: true },
      });
    });
    await page.route("**/api/client/candidate", (route) => {
      client.candidate = { mode: "remote", id: "verified", connection };
      return route.fulfill({ json: client.candidate });
    });
    await page.route("**/api/client/commit", (route) => {
      const body = route.request().postDataJSON();
      assert.deepEqual(body.migration, {
        id: account.id,
        number: 7,
        email: account.email,
      });
      assert.equal(body.local_action, "keep");
      assert.equal(body.candidate_id, "verified");
      Object.assign(client, {
        mode: "remote",
        name: host.name,
        connection_id: "verified",
        connection,
        server_platform: "linux",
        host_id: host.id,
        migration_pending: true,
        candidate: null,
      });
      return route.fulfill({ json: client });
    });
    await page.route("**/api/client/migration", (route) => {
      assert.equal(route.request().headers()["x-cage-connection"], "verified");
      if (route.request().method() === "GET")
        return route.fulfill({
          json: {
            label: account.label,
            number: 7,
            browser: true,
            desktop: true,
            code: true,
          },
        });
      sent++;
      return route.fulfill({
        json:
          sent === 1
            ? { error: "请启用远端插件" }
            : sent === 2
              ? { cookies: "restored", code: "failed", desktop: "queued", partial: true }
              : { cookies: "kept", code: "restored", desktop: "queued" },
      });
    });
  },
});
try {
  page.setDefaultTimeout(6000);
  const click = (name) =>
    page.getByRole("button", { name, exact: true }).click();
  await click("打开 容器迁移");
  await click("迁移到 SSH 主机");
  await click("连接此主机");
  await page.getByRole("radio", { name: /工作账号/ }).check();
  await click("准备并切换到远端");
  await click("网络检查");
  await click("返回导入预览");
  await click("网络检查");
  await click("下一步：导入账号数据");
  assert.equal(sent, 0);
  await click("发送并导入");
  await page.getByText("请启用远端插件").waitFor();
  await click("发送并导入");
  await page.getByRole("heading", { name: "部分数据尚未恢复" }).waitFor();
  await click("重试");
  await page.getByRole("heading", { name: "已导入" }).waitFor();
  await page.getByText("等待首次启动").waitFor();
  assert.equal(sent, 3);
  assert.equal(remotePage, true);
  assert.equal(departingReads, 0, "the outgoing workbench must stop polling after switch confirmation");
  assert.deepEqual(errors, []);
  await click("返回工作台");
} catch (e) {
  console.error(errors, await page.locator("body").innerText());
  throw e;
} finally {
  await browser.close();
}
