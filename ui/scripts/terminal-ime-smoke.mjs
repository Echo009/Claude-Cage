// Replay IME direct commits against the workbench and inspect what the shell receives.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const platform of ["Linux x86_64", "MacIntel", "Win32"]) {
  const inputs = [];
  const { browser, page, errors } = await createWorkbench({
    mockWebSockets: false,
    async beforeNavigate(page) {
      await page.addInitScript(platform => {
        Object.defineProperty(navigator, "platform", { value: platform });
      }, platform);
      await page.routeWebSocket("**/api/**", socket => {
        if (!socket.url().includes("/terminals/")) return socket.close();
        socket.onMessage(message => {
          const { type, data } = JSON.parse(message);
          if (type === "input") {
            inputs.push(data);
            if (data.includes("\r")) socket.send(Buffer.from("INPUT_DONE"));
          }
        });
        socket.send(Buffer.from("$ "));
      });
    },
  });
  try {
    await page.getByRole("button", { name: "启动 Cage 环境", exact: true }).click();
    await page.getByRole("button", { name: "新建终端", exact: true }).first().click();
    await page.getByRole("menuitem", { name: "普通终端", exact: true }).click();
    await page.getByText("$", { exact: true }).first().waitFor();
    const textarea = page.locator(".xterm-helper-textarea");
    await textarea.focus();
    await textarea.evaluate(async el => {
      const key = (type, key, keyCode, options = { shiftKey: true }) => el.dispatchEvent(new KeyboardEvent(type, {
        key, keyCode, ...options, bubbles: true, cancelable: true, composed: true,
      }));
      const commit = data => {
        const init = { inputType: "insertText", data, bubbles: true, composed: true };
        el.dispatchEvent(new InputEvent("beforeinput", init));
        el.value += data;
        el.dispatchEvent(new InputEvent("input", init));
      };
      for (const [order, mark] of [
        ["input-first", "（"],
        ["keydown-first", "）"],
        ["modifier-after-keydown", "？"],
      ]) {
        if (order === "modifier-after-keydown") key("keydown", "Process", 229);
        key("keydown", "Shift", 16);
        if (order === "keydown-first") key("keydown", "Process", 229);
        commit(mark);
        if (order === "input-first") key("keydown", "Process", 229);
        // xterm's keyCode 229 handler reads the textarea on its next timer.
        await new Promise(resolve => setTimeout(resolve, 0));
        key("keyup", "Process", 229);
        key("keyup", "Shift", 16);
      }
      // #1660: replay the WebKit input-source transition captured on macOS.
      // Other platforms commit the same text without this extra keydown.
      const composition = (type, data) => el.dispatchEvent(new CompositionEvent(type, {
        data, bubbles: true, composed: true,
      }));
      const prefix = el.value;
      composition("compositionstart", "");
      composition("compositionupdate", "gi");
      el.value = prefix + "gi";
      await new Promise(resolve => setTimeout(resolve, 0));
      key("keydown", "CapsLock", 20, {});
      if (/Mac/i.test(navigator.platform)) key("keydown", "Unidentified", 0, { isComposing: true });
      el.value = prefix;
      el.dispatchEvent(new InputEvent("input", {
        inputType: "deleteCompositionText", isComposing: true, bubbles: true, composed: true,
      }));
      el.value = prefix + "gi";
      el.dispatchEvent(new InputEvent("input", {
        inputType: "insertFromComposition", data: "gi", isComposing: true, bubbles: true, composed: true,
      }));
      composition("compositionend", "gi");
      key("keyup", "CapsLock", 20, {});
      await new Promise(resolve => setTimeout(resolve, 0));

      // WebKit can deliver the final beforeinput either side of compositionend.
      // Chromium's constructor discards the WebKit-only inputType.
      const finish = (data, endFirst = false) => {
        const event = (type, cancelable = false) => Object.defineProperty(
          new InputEvent(type, { data, isComposing: true, bubbles: true, composed: true, cancelable }),
          "inputType", { value: "insertFromComposition" },
        );
        if (endFirst) composition("compositionend", data);
        if (!el.dispatchEvent(event("beforeinput", true))) return;
        el.value += data;
        el.dispatchEvent(event("input"));
        if (!endFirst) composition("compositionend", data);
      };
      if (/^Linux/.test(navigator.platform)) {
        // #1165: Fcitx can commit without compositionstart. Intentional
        // repetitions must arrive twice, even when the payloads match.
        for (const text of ["你好 ", "世界", "世界"]) {
          key("keydown", "Unidentified", 229, {});
          finish(text);
          await new Promise(resolve => setTimeout(resolve, 0));
          key("keyup", "Unidentified", 229, {});
        }
      }
      for (const [text, endFirst] of [["中文", false], ["拼音", true]]) {
        key("keydown", "Process", 229, {});
        composition("compositionstart", "");
        composition("compositionupdate", text);
        await new Promise(resolve => setTimeout(resolve, 0));
        key("keydown", "Process", 229, { isComposing: true });
        finish(text, endFirst);
        await new Promise(resolve => setTimeout(resolve, 0));
        key("keyup", "Process", 229, {});
      }
    });
    await page.keyboard.press("t");
    await page.keyboard.press("Enter");
    await page.locator(".xterm-rows").getByText(/INPUT_DONE/).waitFor();
    const direct = platform.startsWith("Linux") ? "你好 世界世界" : "";
    assert.equal(inputs.join(""), "（）？gi" + direct + "中文拼音t\r", platform);
    assert.deepEqual(errors, []);
    console.log(platform, "IME direct commits and ordinary input reached the shell once per key.");
  } finally { await browser.close(); }
}
