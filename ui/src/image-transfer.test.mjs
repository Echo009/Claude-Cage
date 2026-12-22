import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("./image-transfer.js", import.meta.url), "utf8")
  .replace(/^import[\s\S]*?;\n/gm, "")
  .replaceAll("export ", "");

function load(reply) {
  const requests = [];
  const api = async (path, body) => {
    requests.push({ path, body });
    return path === "/input/paste/start" ? reply : { ok: true };
  };
  const { prepareClipboardPaste } = vm.runInNewContext(source + "\n({ prepareClipboardPaste })", { api });
  return { prepareClipboardPaste, requests };
}

const handle = "a".repeat(32), context = "c".repeat(32);

test("an image goes to the editor terminal bound when its paste started (#1834)", async () => {
  for (const [terminal, expected] of [[handle, handle], ["", ""], [undefined, ""]]) {
    const { prepareClipboardPaste, requests } = load({ available: true, context, terminal });
    const prepared = prepareClipboardPaste("browser", "tab-1", { terminal: true });
    assert.equal(await prepared.terminal(), expected !== "");
    await prepared.send({ png: "image" });
    assert.equal(requests[0].body.terminal, true);
    const image = requests.find(request => request.path === "/input/image").body;
    assert.equal(image.handle, expected, "the host must not bind another terminal later");
    assert.equal(image.context, context);
  }
});

test("a confirmed terminal whose view changed receives nothing", async () => {
  let valid = true;
  const { prepareClipboardPaste, requests } = load({ available: true, context, terminal: handle });
  const prepared = prepareClipboardPaste("browser", "tab-1", { terminal: true, valid: () => valid });
  assert.equal(await prepared.terminal(), true);
  valid = false;
  await assert.rejects(prepared.send({ png: "image" }), /已切换/);
  assert.ok(!requests.some(request => request.path === "/input/image"));
});

test("a paste that does not ask about a terminal carries no terminal binding", async () => {
  const { prepareClipboardPaste, requests } = load({ available: true, context, terminal: handle });
  const prepared = prepareClipboardPaste("desktop", "desktop");
  assert.equal(await prepared.terminal(), false);
  await prepared.send({ png: "image" });
  assert.equal(requests[0].body.terminal, undefined);
  assert.equal("handle" in requests.find(request => request.path === "/input/image").body, false);
});
