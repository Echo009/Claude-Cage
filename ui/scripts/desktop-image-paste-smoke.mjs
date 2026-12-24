// Drive real RFB clients and input queues, with isolated per-account displays.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

for (const platform of ["MacIntel", "Win32", "Linux x86_64"]) {
  const display = await startDisplay(
    process.env.CAGE_UI_URL || "http://127.0.0.1:5198",
  );
  const png =
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a/e8AAAAASUVORK5CYII=";
  const instances = [
    "1234567890abcdef12345678",
    "1234567890abcdef12345679",
  ].map((id, i) => ({
    id,
    account_id: (i ? "b" : "a").repeat(24),
    label: "测试 " + (i + 1),
    number: i + 1,
    running: true,
    generation: 1,
  }));
  const transfer = (i) =>
    "10000000-2222-4333-8444-" + String(i).padStart(12, "0");
  let reads = 0,
    clipboard = { png };
  const starts = [],
    images = [],
    cancels = [];
  const { browser, page, errors } = await createWorkbench({
    url: display.url,
    mockWebSockets: false,
    nativeRequest: (request) => {
      if (request.action === "clipboardReadContent") {
        reads++;
        return clipboard;
      }
    },
    beforeNavigate: async (page, state) => {
      await page.addInitScript(
        (platform) =>
          Object.defineProperty(navigator, "platform", { value: platform }),
        platform,
      );
      Object.assign(state.status, {
        ready: true,
        vm_running: true,
        account_desktops_supported: true,
        desktop_catalog_revision: 1,
      });
      await page.route("**/api/desktop-instances", (route) =>
        route.fulfill({
          json: {
            supported: true,
            instances,
            accounts: instances.map((a) => ({ ...a, id: a.account_id })),
            redirects: {},
            default_removed: true,
          },
        }),
      );
      await page.route("**/api/desktop-instances/*/vnc-credentials", (route) =>
        route.fulfill({ json: { password: "fixture", display_scale: 1 } }),
      );
      await page.route("**/api/input/paste/start", (route) => {
        starts.push(route.request().postDataJSON());
        return route.fulfill({
          json: { available: true, transfer: transfer(starts.length) },
        });
      });
      await page.route("**/api/input/paste/cancel", (route) => {
        cancels.push(route.request().postDataJSON());
        return route.fulfill({ json: { ok: true } });
      });
      await page.route("**/api/input/image", (route) => {
        images.push(route.request().postDataJSON());
        return route.fulfill({ json: { ok: true } });
      });
    },
  });
  const show = async (i) => {
    await page
      .getByRole("button", {
        name: new RegExp("#0" + (i + 1) + " 测试 " + (i + 1)),
      })
      .first()
      .click();
    const pane = page.locator("#desktop-pane-" + instances[i].id);
    await pane.locator(".remote-text-input").waitFor({ state: "attached" });
    await pane.locator("canvas").click({ position: { x: 50, y: 50 } });
  };
  page.setDefaultTimeout(5000);
  try {
    await page
      .getByRole("button", { name: "Claude Desktop", exact: true })
      .click();
    await show(0);
    const paste = async () => {
      const cancelled = page.waitForResponse("**/api/input/paste/cancel");
      await page.keyboard.press(
        platform === "MacIntel" ? "Meta+v" : "Control+v",
      );
      await cancelled;
    };
    await paste();
    assert.equal(reads, 1);
    assert.deepEqual(images, [
      {
        png,
        target: "desktop",
        desktop: instances[0].id,
        transfer: transfer(1),
      },
    ]);
    const held = Promise.withResolvers();
    clipboard = held.promise;
    const started = page.waitForResponse("**/api/input/paste/start");
    const pending = paste();
    await started;
    await show(1);
    held.resolve({ png });
    await pending;
    assert.equal(
      images.length,
      1,
      "a late clipboard read reached another instance",
    );
    clipboard = { png };
    await paste();
    assert.equal(images.length, 2);
    assert.equal(images[1].desktop, instances[1].id);
    assert.equal(images[1].transfer, transfer(3));
    const expected = [instances[0].id, instances[0].id, instances[1].id];
    assert.deepEqual(
      starts.map((s) => s.desktop),
      expected,
    );
    assert.deepEqual(
      cancels.map((s) => s.desktop),
      expected,
    );
    assert.deepEqual(
      cancels.map((s) => s.transfer),
      [1, 2, 3].map(transfer),
    );
    assert.deepEqual(errors, []);
    console.log(
      platform,
      "PASS account paste, cancel after switching, original destination, next instance",
    );
  } finally {
    await browser.close();
    await display.close();
  }
}
