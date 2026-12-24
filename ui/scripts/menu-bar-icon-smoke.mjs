import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const [platform, native] of [["MacIntel", true], ["MacIntel", false], ["Win32", true], ["Linux x86_64", true]]) {
  let visible = false;
  const writes = [];
  let rejectWrite = false;
  const { browser, page, errors } = await createWorkbench({
    beforeNavigate: page => page.addInitScript(({ platform, native }) => {
      Object.defineProperty(navigator, "platform", { value: platform });
      if (!native) Object.defineProperty(window, "webkit", { get: () => undefined, set() {} });
    }, { platform, native }),
    nativeRequest: ({ action, enabled }) => {
      if (action !== "menuBarIcon") return null;
      if (enabled !== undefined) {
        if (rejectWrite) throw new Error("保存失败");
        writes.push(enabled);
        visible = enabled;
      }
      return visible;
    },
  });
  try {
    page.setDefaultTimeout(6000);
    const open = async () => {
      await page.getByRole("button", { name: /^设置/ }).click();
      await page.getByRole("button", { name: "外观", exact: true }).click();
      await page.getByRole("switch", { name: "使用指针光标" }).waitFor();
    };
    await open();
    const toggle = page.getByRole("switch", { name: "在菜单栏显示 Cage 图标" });
    if (platform === "MacIntel" && native) {
      await toggle.waitFor();
      assert.equal(await toggle.isChecked(), false);
      await toggle.check();
      await page.locator('input[role="switch"][aria-label="在菜单栏显示 Cage 图标"]:checked:enabled').waitFor();
      await page.reload();
      await open();
      await toggle.waitFor();
      assert.equal(await toggle.isChecked(), true);
      await toggle.uncheck();
      await page.locator('input[role="switch"][aria-label="在菜单栏显示 Cage 图标"]:not(:checked):enabled').waitFor();
      rejectWrite = true;
      await toggle.click();
      await page.getByRole("alert").filter({ hasText: "保存失败" }).waitFor();
      assert.equal(await toggle.isChecked(), false);
      assert.equal(await toggle.isEnabled(), true);
      assert.deepEqual(writes, [true, false]);
    } else {
      assert.equal(await toggle.count(), 0);
      assert.deepEqual(writes, []);
    }
    assert.deepEqual(errors, []);
    console.log("PASS", platform, native ? "desktop" : "browser");
  } finally { await browser.close(); }
}
