import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createWorkbench, importViewBase } from "./workbench-fixture.mjs";
import { join } from "node:path";
const dir = process.env.CAGE_IMPORT_PLUGIN_VIEW;
if (!dir)
  throw new Error(
    "Set CAGE_IMPORT_PLUGIN_VIEW to the environment-import plugin view directory.",
  );
const exit = "b".repeat(24),
  old = "c".repeat(24),
  a = "a".repeat(24),
  d = "d".repeat(24),
  e = "e".repeat(24);

async function scenario(withRelays, single = false) {
  let fail = true,
    localCalls = 0,
    deviceCalls = 0,
    accountCalls = 0;
  const route = withRelays
    ? [{ relay: { strategy: "fallback", node_ids: [a, d] } }, { node_id: old }]
    : [{ node_id: old }];
  const proxy = {
    selected: old,
    route_hops: structuredClone(route),
    route: [],
    active: true,
    running: true,
    core_available: true,
    network_open: false,
    state: "paused",
    port: 17896,
    sources: [
      {
        id: "airport",
        name: "本机中转",
        nodes: [
          { id: a, name: "香港 01", type: "ss" },
          { id: d, name: "新加坡 01", type: "ss" },
          { id: e, name: "日本 01", type: "ss" },
          ...Array.from({ length: 80 }, (_, i) => ({ id: `fixture-${i}`, name: `美国 ${i + 1}`, type: "ss" })),
        ],
      },
      {
        id: "old-source",
        name: "原有出口",
        nodes: [{ id: old, name: "旧出口", type: "socks5" }],
      },
      {
        id: "package",
        name: "包内出口",
        nodes: [{ id: exit, name: "SOCKS5 · MY", type: "socks5" }],
      },
    ],
  };
  const { page, browser, state, errors } = await createWorkbench({
    waitForReady: false,
    beforeNavigate: async (page, state) => {
      state.status.local_vm_storage = true;
      state.status.ready = !single;
      state.status.vm_running = !single;
      if (single) {
        await page.route("**/api/start", async (request) => {
          assert.equal(proxy.selected, exit);
          assert.equal(accountCalls, 0);
          state.status.vm_running = state.status.ready = true;
          proxy.network_open = true;
          proxy.state = "ready";
          await request.fulfill({ json: { id: "start" } });
        });
      }
      await page.route("**" + importViewBase + "*", async (route) => {
        const file = new URL(route.request().url()).pathname.split("/").at(-1);
        const body = await readFile(`${dir}/${file}`);
        await route.fulfill({
          body,
          contentType: file.endsWith(".html")
            ? "text/html"
            : file.endsWith(".css")
              ? "text/css"
              : "application/javascript",
        });
      });
      await page.route("**/api/host-tools**", async (route) => {
        const body = route.request().postDataJSON();
        if (new URL(route.request().url()).pathname.endsWith("/call")) {
          let result;
          if (body.name === "preview_package")
            result = {
              preview: "preview-token",
              label: "测试导入账号",
              email: "person@example.test",
              plan: "",
              can_replace: true,
              has_device: !single,
              can_overwrite: withRelays,
              country: "MY",
              timezone: "Asia/Kuala_Lumpur",
              needs_front: true,
              line: "SOCKS5 · MY（包内出口）",
              cookie_count: 1,
              session_count: 0,
              expired_count: 0,
              duplicate_count: 0,
              code_present: false,
              google_session: withRelays || accountCalls > 0 ? true : single ? null : false,
              web_session: accountCalls === 0,
              browser_state_present: withRelays,
              desktop_session: false,
              width: 1600,
              height: 900,
            };
          else if (body.name === "use_local_network") {
            localCalls++;
            result = {exit_node_id: ""};
          } else if (body.name === "prepare_network")
            result = { exit_node_id: exit };
          else if (body.name === "migrate_device") {
            assert.ok(proxy.network_open);
            assert.equal(accountCalls, 0);
            deviceCalls++;
            result = { running: true };
          } else if (body.name === "migration_status") {
            result = { running: false };
          } else if (body.name === "import_here") {
            assert.ok(proxy.network_open);
            assert.equal(proxy.selected, exit);
            accountCalls++;
            result = {
              label: "测试导入账号",
              cookies: accountCalls > 1 ? "kept" : single ? "pending" : "restored",
              cookie_count: withRelays || single || accountCalls > 1 ? 0 : 1,
              browser_state: withRelays,
              network: accountCalls === 1 ? "selected" : "kept",
              imported_exit: accountCalls === 1 ? {
                name: "SOCKS5 · MY", address: "198.51.100.24:10800",
                ip: single ? undefined : "203.0.113.90",
              } : undefined,
            };
          } else result = { cancelled: true };
          return route.fulfill({
            json: {
              structuredContent: result,
              content: [{ type: "text", text: "完成" }],
            },
          });
        }
        return route.fulfill({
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
        });
      });
      await page.route("**/api/proxy**", async (route) => {
        const path = new URL(route.request().url()).pathname;
        if (path === "/api/proxy") return route.fulfill({ json: proxy });
        if (path === "/api/proxy/route") {
          const body = route.request().postDataJSON();
          proxy.route_hops =
            body.hops || body.node_ids.map((id) => ({ node_id: id }));
          proxy.selected = proxy.route_hops.at(-1).node_id;
          proxy.network_open = !fail && state.status.vm_running;
          proxy.state = fail ? "paused" : proxy.network_open ? "ready" : "prepared";
          state.status.job = {
            id: "route-job",
            running: false,
            ...(fail ? { error: "出口暂时不可达", settings_saved: true } : {}),
          };
          return route.fulfill({ json: { id: "route-job" } });
        }
        return route.fulfill({ json: { connections: [], delay: 20 } });
      });
    },
  });
  try {
    await page
      .getByRole("button", { name: "打开 容器迁移", exact: true })
      .click();
    const frame = page.frameLocator('iframe[title="容器迁移"]');
    await frame
      .getByRole("button", { name: "选择环境包", exact: true })
      .click();
    await frame.getByRole("heading", {name:"选择导入方式"}).waitFor();
    assert.equal(await frame.locator("#google").innerText(),
      withRelays ? "有未过期的登录记录" : single ? "无法判断登录状态" : "未检测到登录记录");
    assert.equal(await frame.locator("#web").innerText(), "有未过期的登录记录");
    assert.equal(await frame.locator("#overwriteChoice").isVisible(), withRelays);
    if (!single) assert.ok(await frame.locator('[value="separate"]').isChecked());
    await frame.locator(withRelays ? '[value="overwrite"]' : '[value="account"]').check();
    if (single) {
      await frame.locator("#useExit").uncheck();
      await frame.getByRole("button", { name: "下一步：配置网络" }).click();
      await page.getByRole("heading", { name: "配置导入环境的网络" }).waitFor();
      assert.equal(localCalls, 1);
      assert.equal(await page.locator(".proxy-imported-exit").count(),0);
      await page.getByRole("button",{name:"返回导入预览",exact:true}).click();
      await frame.locator("#useExit").check();
    }
    await frame.getByRole("button", { name: "下一步：配置网络" }).click();
    await page.getByRole("heading", { name: "配置导入环境的网络" }).waitFor();
    const next = page.getByRole("button", { name: "下一步：导入账号数据" });
    assert.equal(await next.isDisabled(), true);
    assert.equal(accountCalls, 0);
    assert.equal(await page.getByRole("button", { name: "链式代理", exact: true }).getAttribute("aria-pressed"), "true");
    assert.equal(await page.locator(".proxy-node-list .proxy-node").count(), 6);
    const footerBox = await next.boundingBox();
    assert.ok(footerBox.y >= 0 && footerBox.y + footerBox.height <= page.viewportSize().height);
    const expandNodes = page.locator(".proxy-node-toggle");
    await expandNodes.click();
    assert.ok(await page.locator(".proxy-node-list .proxy-node").count() > 80);
    assert.deepEqual(await next.boundingBox(), footerBox);
    await expandNodes.click();
    assert.equal(await page.locator(".proxy-node-list .proxy-node").count(), 6);
    await page.locator(".proxy-imported-exit").waitFor();
    assert.equal(
      await page.locator(".proxy-imported-exit").innerText(),
      "SOCKS5 · MY",
    );
    if (withRelays) {
      const combo = page.getByRole("combobox", {
        name: "中转节点",
        exact: true,
      });
      await combo.scrollIntoViewIfNeeded();
      await combo.focus();
      const box = await page.locator(".proxy-imported-exit").boundingBox();
      await combo.press("Enter");
      await page.getByRole("listbox").waitFor();
      assert.deepEqual(
        await page.locator(".proxy-imported-exit").boundingBox(),
        box,
      );
      await combo.press("Escape");
      await page.getByRole("listbox").waitFor({ state: "hidden" });
      assert.equal(
        await combo.evaluate((el) => document.activeElement === el),
        true,
      );
      await combo.press("Enter");
      await combo.press("ArrowDown");
      await combo.press("Escape");
      assert.deepEqual(
        await page.locator(".proxy-imported-exit").boundingBox(),
        box,
      );
    } else
      assert.equal(
        await page
          .getByRole("combobox", { name: "中转节点", exact: true })
          .count(),
        1,
      );
    await page
      .getByRole("button", { name: "返回导入预览", exact: true })
      .click();
    await frame.getByRole("heading", { name: "选择导入方式" }).waitFor();
    assert.equal(accountCalls, 0);
    await frame.getByRole("button", { name: "下一步：配置网络" }).click();
    await page.getByRole("heading", { name: "配置导入环境的网络" }).waitFor();
    {
      const combo = page.getByRole("combobox", {
        name: "中转节点",
        exact: true,
      });
      await combo.click();
      await page.getByRole("option").filter({ hasText: "日本 01" }).click();
      await combo.press("Escape");
      assert.ok((await combo.innerText()).includes("日本 01"));
    }
    if (single) await page.getByRole("button", { name: "单节点", exact: true }).click();
    await page.getByRole("button", { name: "应用代理", exact: true }).click();
    await page.getByText("出口暂时不可达", { exact: true }).first().waitFor();
    if (single) assert.equal(await page.getByRole("button", { name: "单节点", exact: true }).getAttribute("aria-pressed"), "true");
    assert.equal(await next.isDisabled(), true);
    assert.equal(accountCalls, 0);
    fail = false;
    await page.getByRole("button", { name: /^(应用代理|重新应用)$/ }).click();
    if (single) {
      const start = page.getByRole("button", { name: "启动并检查", exact: true });
      await start.waitFor({timeout: 6000});
      assert.equal(await next.isDisabled(), true);
      assert.equal(accountCalls, 0);
      await start.click();
    }
    await next.waitFor();
    await page.waitForFunction(
      () =>
        ![...document.querySelectorAll("button")].find(
          (b) => b.textContent === "下一步：导入账号数据",
        )?.disabled,
    );
    if (process.env.CAGE_IMPORT_SCREENSHOT_DIR)
      await page.screenshot({
        path: join(
          process.env.CAGE_IMPORT_SCREENSHOT_DIR,
          `${process.env.CAGE_TEST_BROWSER || "chromium"}-${withRelays ? "relay" : "empty"}.png`,
        ),
        fullPage: true,
      });
    await next.click();
    await frame
      .getByRole("heading", { name: withRelays ? "确认覆盖本机设备" : "导入账号数据", exact: true })
      .waitFor();
    assert.equal(accountCalls, 0);
    await frame
      .getByRole("button", { name: withRelays ? "覆盖并重启" : "导入账号数据", exact: true })
      .click();
    await frame.locator("#done").waitFor();
    const loginResult = site => frame.locator("#result-" + site).innerText({ timeout: 2500 });
    assert.equal(await loginResult("google"), withRelays ? "已恢复登录记录" : single ? "无法判断包内登录状态" : "包内未检测到登录记录");
    assert.equal(await loginResult("web"), single ? "包内有登录记录，恢复结果待确认" : "已恢复登录记录");
    if (!withRelays && !single) await frame.getByText(/已恢复 1 条浏览器 Cookie/).waitFor();
    assert.equal(await frame.locator("#exitNode").innerText(), "SOCKS5 · MY · 198.51.100.24:10800");
    assert.equal(await frame.locator("#exitIP").isVisible(), !single);
    if (!single) assert.equal(await frame.locator("#exitIP").innerText(), "203.0.113.90");
    if (withRelays && process.env.CAGE_IMPORT_SCREENSHOT_DIR)
      await frame.locator("#done").screenshot({
        path: join(process.env.CAGE_IMPORT_SCREENSHOT_DIR, `${process.env.CAGE_TEST_BROWSER || "chromium"}-result.png`),
      });
    assert.equal(accountCalls, 1);
    assert.equal(deviceCalls, withRelays ? 1 : 0);
    assert.equal(proxy.selected, exit);
    assert.deepEqual(
      proxy.route_hops,
      single ? [{ node_id: exit }] : withRelays
        ? [
            { relay: { strategy: "fallback", node_ids: [a, d, e] } },
            { node_id: exit },
          ]
        : [{ node_id: e }, { node_id: exit }],
    );
    if (!withRelays && !single) {
      // Reuse the same iframe and route, but decline the second package's exit.
      await frame.getByRole("button", { name: "继续导入" }).click();
      await frame.getByRole("button", { name: "选择环境包" }).click();
      await frame.getByRole("heading", { name: "选择导入方式" }).waitFor();
      await frame.locator('[value="account"]').check();
      await frame.locator("#useExit").uncheck();
      await frame.getByRole("button", { name: "下一步：配置网络" }).click();
      await next.click({ timeout: 8000 });
      await frame.getByRole("button", { name: "导入账号数据", exact: true }).click();
      await frame.getByText(/已保留当前网络/).waitFor();
      assert.equal(await loginResult("google"), "包内有登录记录，已保留现有浏览器数据");
      assert.equal(await loginResult("web"), "包内未检测到登录记录");
      assert.equal(await frame.locator("#exitSummary").isVisible(), false);
      assert.equal(await frame.locator("#exitNode").textContent(), "");
      assert.equal(await frame.locator("#exitIP").textContent(), "");
      assert.equal(localCalls, 1);
    }
    assert.deepEqual(errors, []);
    console.log(
      JSON.stringify({
        engine: process.env.CAGE_TEST_BROWSER || "chromium",
        withRelays,
        single,
        passed: true,
      }),
    );
  } finally {
    await browser.close();
  }
}
await scenario(true);
await scenario(false);
await scenario(false, true);
