import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const source = readFileSync(new URL("./browser-agent.mjs", import.meta.url), "utf8");
const match = source.match(/function applySoftwareWebGLFlags[\s\S]*?\n\}/);
assert.ok(match, "applySoftwareWebGLFlags helper must exist in browser-agent.mjs");
assert.ok(source.includes("applySoftwareWebGLFlags(flags);"), "browser-agent.mjs must invoke applySoftwareWebGLFlags(flags)");

function loadHelper(hasRenderNodeDefault = false) {
  return vm.runInNewContext(`${match[0]}\napplySoftwareWebGLFlags;`, {
    existsSync: () => hasRenderNodeDefault,
  });
}

test("software rendering path without VirGL enables SwiftShader WebGL once", () => {
  const apply = loadHelper(false);
  const flags = ["--no-first-run", "--window-size=1440,900"];
  apply(flags);
  assert.deepEqual(flags, ["--no-first-run", "--window-size=1440,900", "--enable-unsafe-swiftshader"]);
  // Calling again or starting with flag already injected must not duplicate.
  apply(flags);
  assert.equal(flags.filter(f => f === "--enable-unsafe-swiftshader").length, 1);
});

test("VirGL render node present does not force SwiftShader unless explicitly requested", () => {
  const apply = loadHelper(true);
  const autoFlags = ["--no-first-run"];
  apply(autoFlags);
  assert.ok(!autoFlags.includes("--enable-unsafe-swiftshader"));

  const glFlags = ["--no-first-run", "--use-gl=angle", "--use-angle=gl", "--enable-zero-copy"];
  apply(glFlags);
  assert.ok(!glFlags.includes("--enable-unsafe-swiftshader"));

  const softwareFlags = ["--no-first-run", "--use-gl=angle", "--use-angle=swiftshader"];
  apply(softwareFlags);
  assert.ok(softwareFlags.includes("--enable-unsafe-swiftshader"));
});

test("explicit hardware ANGLE backend without render node does not add SwiftShader", () => {
  const apply = loadHelper(false);
  for (const angle of ["gl", "vulkan", "metal", "d3d11"]) {
    const flags = ["--no-first-run", "--use-gl=angle", `--use-angle=${angle}`];
    apply(flags);
    assert.ok(!flags.includes("--enable-unsafe-swiftshader"), `unexpected SwiftShader for ${angle}`);
  }
});

test("disabled WebGL or 3D APIs never enables SwiftShader", () => {
  const apply = loadHelper(false);
  for (const disable of ["--disable-webgl", "--disable-3d-apis"]) {
    const flags = ["--no-first-run", disable];
    apply(flags);
    assert.ok(!flags.includes("--enable-unsafe-swiftshader"), `unexpected SwiftShader when ${disable} is set`);
  }
});
