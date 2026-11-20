import assert from "node:assert/strict";
import { chmod, mkdir, mkdtemp, realpath, rm, stat } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { createBootstrapStage } from "./bundle-cloud-kit.mjs";

test("createBootstrapStage respects writable TMPDIR and CAGE_BUILD_TMPDIR", async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), "cage-cloud-kit-test-"));
  const customTmp = path.join(root, "custom-tmp");
  const cageTmp = path.join(root, "cage-tmp");
  const fallback = path.join(root, "workspace-fallback");
  await mkdir(customTmp);
  await mkdir(cageTmp);
  t.after(() => rm(root, { recursive: true, force: true }));

  const fromTmpdir = createBootstrapStage({ TMPDIR: customTmp }, fallback);
  assert.equal(await realpath(path.dirname(fromTmpdir)), await realpath(customTmp));
  assert.ok(path.basename(fromTmpdir).startsWith("cage-bootstrap-"));
  assert.ok((await stat(fromTmpdir)).isDirectory());

  const fromCageTmp = createBootstrapStage({ TMPDIR: customTmp, CAGE_BUILD_TMPDIR: cageTmp }, fallback);
  assert.equal(await realpath(path.dirname(fromCageTmp)), await realpath(cageTmp));
});

test(
  "createBootstrapStage falls back to workspace tmp when TMPDIR is unwritable",
  { skip: process.platform === "win32" || process.getuid?.() === 0 },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-cloud-kit-ro-"));
    const readonlyTmp = path.join(root, "readonly-tmp");
    const fallback = path.join(root, "_output", "tmp");
    await mkdir(readonlyTmp);
    await chmod(readonlyTmp, 0o555);
    t.after(async () => {
      await chmod(readonlyTmp, 0o755).catch(() => {});
      await rm(root, { recursive: true, force: true });
    });

    const stage = createBootstrapStage({ TMPDIR: readonlyTmp }, fallback);
    assert.equal(await realpath(path.dirname(stage)), await realpath(fallback));
    assert.ok(path.basename(stage).startsWith("cage-bootstrap-"));
    assert.ok((await stat(stage)).isDirectory());
  },
);
