import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmod, mkdir, mkdtemp, readFile, realpath, rm, stat, symlink, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(scriptDir, "..");
const buildEnvScript = path.join(scriptDir, "macos-build-env.sh");

function runBash(body, { cwd = repoRoot, env = process.env } = {}) {
  return spawnSync("/bin/bash", ["-euo", "pipefail", "-c", body], {
    cwd,
    env,
    encoding: "utf8",
  });
}

async function writeExecutable(dir, name, body) {
  const filePath = path.join(dir, name);
  await writeFile(filePath, `#!/bin/bash\nset -euo pipefail\n${body}\n`);
  await chmod(filePath, 0o755);
  return filePath;
}

test(
  "macos_clear_bundle_attributes makes read-only files writable, clears FinderInfo, and stays silent without detritus (#591)",
  { skip: process.platform !== "darwin" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-xattr-ro-"));
    const bundle = path.join(root, "Cage.app");
    const license = path.join(bundle, "Contents/Resources/licenses/tailnet-go/pkg@v1/LICENSE");
    const marker = path.join(bundle, "Contents/Resources/marker.txt");
    t.after(async () => {
      await chmod(license, 0o644).catch(() => {});
      await rm(root, { recursive: true, force: true });
    });

    await mkdir(path.dirname(license), { recursive: true });
    await writeFile(license, "MIT\n");
    await chmod(license, 0o444);
    await writeFile(marker, "hello\n");
    // Attach real FinderInfo detritus to verify xattr -cr clears it.
    const setAttr = spawnSync(
      "xattr",
      ["-wx", "com.apple.FinderInfo", "0000000000000000000000000000000100000000000000000000000000000000", marker],
      { encoding: "utf8" },
    );
    assert.equal(setAttr.status, 0, setAttr.stderr);

    const result = runBash(`source "${buildEnvScript}"\nmacos_clear_bundle_attributes "${bundle}"`, { cwd: root });
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stderr.trim(), "", "should not emit sync-directory warning when no detritus remains");
    assert.equal((await stat(license)).mode & 0o777, 0o644);

    const attrsAfter = spawnSync("xattr", ["-r", bundle], { encoding: "utf8" });
    assert.ok(!attrsAfter.stdout.includes("com.apple.FinderInfo"), attrsAfter.stdout);
  },
);

test(
  "macos_clear_bundle_attributes warns only when codesign-blocking detritus remains, not on com.apple.provenance (#591)",
  { skip: process.platform !== "darwin" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-xattr-mock-"));
    const bin = path.join(root, "bin");
    const bundle = path.join(root, "Cage.app");
    await mkdir(bin);
    await mkdir(bundle);
    t.after(() => rm(root, { recursive: true, force: true }));

    await writeExecutable(
      bin,
      "xattr",
      `if [[ "$1" == -cr ]]; then exit 1; fi
if [[ "$1" == -r ]]; then printf '%s\\n' "$FAKE_XATTR_LIST"; exit 0; fi`,
    );

    const baseEnv = { ...process.env, PATH: `${bin}:${process.env.PATH}` };

    const provenanceOnly = runBash(`source "${buildEnvScript}"\nmacos_clear_bundle_attributes "${bundle}"`, {
      cwd: root,
      env: { ...baseEnv, FAKE_XATTR_LIST: `${bundle}/LICENSE: com.apple.provenance` },
    });
    assert.equal(provenanceOnly.status, 0);
    assert.equal(provenanceOnly.stderr.trim(), "");

    const withFileProvider = runBash(`source "${buildEnvScript}"\nmacos_clear_bundle_attributes "${bundle}"`, {
      cwd: root,
      env: { ...baseEnv, FAKE_XATTR_LIST: `${bundle}/Contents/MacOS/Cage: com.apple.fileprovider.fpfs#P` },
    });
    assert.equal(withFileProvider.status, 0);
    assert.match(withFileProvider.stderr, /Could not clear extended attributes/);

    const withFinderInfo = runBash(`source "${buildEnvScript}"\nmacos_clear_bundle_attributes "${bundle}"`, {
      cwd: root,
      env: { ...baseEnv, FAKE_XATTR_LIST: `${bundle}/Contents/MacOS/Cage: com.apple.FinderInfo` },
    });
    assert.equal(withFinderInfo.status, 0);
    assert.match(withFinderInfo.stderr, /Could not clear extended attributes/);
  },
);

test(
  "macos_candidate_sdks and macos_check_toolchain discover Xcode symlink SDKs and ignore broken symlinks (#440)",
  { skip: process.platform !== "darwin" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-sdk-symlink-"));
    const workspace = path.join(root, "repo");
    const bin = path.join(root, "bin");
    const developer = path.join(root, "Xcode.app/Contents/Developer");
    const sdksDir = path.join(developer, "Platforms/MacOSX.platform/Developer/SDKs");
    const realSdk = path.join(sdksDir, "MacOSX.sdk");
    const symlinkSdk = path.join(sdksDir, "MacOSX26.5.sdk");
    const brokenSymlink = path.join(sdksDir, "MacOSX99.0.sdk");
    const regularFile = path.join(sdksDir, "not-a-dir");
    const fileSymlink = path.join(sdksDir, "MacOSX98.0.sdk");
    t.after(() => rm(root, { recursive: true, force: true }));

    await mkdir(workspace, { recursive: true });
    await mkdir(bin, { recursive: true });
    await mkdir(realSdk, { recursive: true });
    await writeFile(regularFile, "not a directory\n");
    await symlink("MacOSX.sdk", symlinkSdk);
    await symlink("DoesNotExist.sdk", brokenSymlink);
    await symlink("not-a-dir", fileSymlink);

    const listResult = runBash(`source "${buildEnvScript}"\nmacos_candidate_sdks "${developer}"`, { cwd: workspace });
    assert.equal(listResult.status, 0, listResult.stderr);
    const candidates = listResult.stdout.trim().split("\n");
    assert.equal(candidates[0], realSdk, "active Xcode MacOSX.sdk should be tried first");
    assert.ok(candidates.includes(symlinkSdk), "versioned symlink MacOSX26.5.sdk must be discovered");
    assert.ok(!candidates.includes(brokenSymlink), "dangling symlink must be skipped");
    assert.ok(!candidates.includes(fileSymlink), "symlink to regular file must be skipped");

    // Test end-to-end fallback when ONLY the versioned symlink SDK links cleanly
    // (simulating Xcode/CLT symlinked SDK fallback after arm64e.x1 tapi failure).
    await writeExecutable(bin, "xcode-select", `printf '%s\\n' "${developer}"`);
    await writeExecutable(
      bin,
      "xcrun",
      `if [[ "$1" == swiftc ]]; then exit 0; fi
if [[ "$1" == clang ]]; then
  if [[ "\${SDKROOT:-}" == "${symlinkSdk}" ]]; then
    while [[ $# -gt 0 ]]; do
      if [[ "$1" == -o ]]; then shift; printf 'ok' > "$1"; fi
      shift
    done
    exit 0
  fi
  echo "CoreFoundation.tbd:4:54: error: unknown architecture arm64e.x1-macos" >&2
  exit 1
fi
exit 1`,
    );

    const env = { ...process.env, PATH: `${bin}:${process.env.PATH}` };
    delete env.SDKROOT;
    const checkResult = runBash(`source "${buildEnvScript}"\nmacos_check_toolchain\nprintf 'SELECTED=%s\\n' "$SDKROOT"`, {
      cwd: workspace,
      env,
    });
    assert.equal(checkResult.status, 0, checkResult.stderr);
    assert.equal(checkResult.stdout.trim(), `SELECTED=${symlinkSdk}`);
    assert.match(checkResult.stderr, /The default macOS SDK is newer than this clang/);
  },
);

test(
  "stage-dir selection prefers writable temp outside checkout (#224) and falls back to workspace tmp/caches in sandbox (#432)",
  { skip: process.platform !== "darwin" || process.getuid?.() === 0 },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-stage-selection-"));
    const workspace = path.join(root, "synced-checkout");
    const writableTmp = path.join(root, "writable-tmp");
    const readonlyDir = path.join(root, "readonly-sandbox");
    const fakeHome = path.join(readonlyDir, "home");
    const bin = path.join(root, "bin");
    await mkdir(workspace, { recursive: true });
    await mkdir(writableTmp, { recursive: true });
    await mkdir(fakeHome, { recursive: true });
    await mkdir(bin, { recursive: true });
    await chmod(fakeHome, 0o555);
    await chmod(readonlyDir, 0o555);
    t.after(async () => {
      await chmod(readonlyDir, 0o755).catch(() => {});
      await chmod(fakeHome, 0o755).catch(() => {});
      await rm(root, { recursive: true, force: true });
    });

    // 1. Writable system temp: stage dir must live outside $PWD/_output.
    const writableEnv = { ...process.env, TMPDIR: writableTmp };
    delete writableEnv.CAGE_BUILD_TMPDIR;
    const normalResult = runBash(
      `source "${buildEnvScript}"
stage="$(macos_make_stage_dir cage-app-build)"
printf '%s\\n' "$stage"
rm -rf "$stage"`,
      { cwd: workspace, env: writableEnv },
    );
    assert.equal(normalResult.status, 0, normalResult.stderr);
    const normalStage = normalResult.stdout.trim();
    assert.equal(await realpath(path.dirname(normalStage)), await realpath(writableTmp));
    assert.ok(!normalStage.startsWith(workspace), "writable temp stage must stay outside synced workspace");

    // 2. Unwritable temp & caches (workspace-only sandbox): redirect TMPDIR/GOTMPDIR/GOCACHE and fall back stage dir.
    await writeExecutable(
      bin,
      "getconf",
      `if [[ "$1" == DARWIN_USER_CACHE_DIR ]]; then printf '%s\\n' "${readonlyDir}/darwin-cache"; exit 0; fi
exec /usr/bin/getconf "$@"`,
    );
    const sandboxEnv = {
      ...process.env,
      PATH: `${bin}:${process.env.PATH}`,
      HOME: fakeHome,
      TMPDIR: readonlyDir,
      GOTMPDIR: path.join(readonlyDir, "gotmp"),
      GOCACHE: path.join(readonlyDir, "gocache"),
      npm_config_cache: path.join(readonlyDir, "npm"),
      UV_CACHE_DIR: path.join(readonlyDir, "uv"),
    };
    delete sandboxEnv.CAGE_BUILD_TMPDIR;

    const sandboxResult = runBash(
      `source "${buildEnvScript}"
macos_prepare_caches
stage="$(macos_make_stage_dir cage-app-build)"
printf 'TMPDIR=%s\\nGOTMPDIR=%s\\nGOCACHE=%s\\nNPM=%s\\nUV=%s\\nSTAGE=%s\\nSWIFT=%s\\n' \
  "$TMPDIR" "$GOTMPDIR" "$GOCACHE" "$npm_config_cache" "$UV_CACHE_DIR" "$stage" "\${swift_flags[*]}"
rm -rf "$stage"`,
      { cwd: workspace, env: sandboxEnv },
    );
    assert.equal(sandboxResult.status, 0, sandboxResult.stderr);
    const values = Object.fromEntries(
      sandboxResult.stdout
        .trim()
        .split("\n")
        .map((line) => {
          const idx = line.indexOf("=");
          return [line.slice(0, idx), line.slice(idx + 1)];
        }),
    );
    const wsReal = await realpath(workspace);
    assert.equal(await realpath(values.TMPDIR), path.join(wsReal, "_output", "tmp"));
    assert.equal(await realpath(values.GOTMPDIR), path.join(wsReal, "_output", "tmp"));
    assert.equal(await realpath(values.GOCACHE), path.join(wsReal, "_output", "cache", "go-build"));
    assert.equal(await realpath(values.NPM), path.join(wsReal, "_output", "cache", "npm"));
    assert.equal(await realpath(values.UV), path.join(wsReal, "_output", "cache", "uv"));
    assert.equal(await realpath(path.dirname(values.STAGE)), path.join(wsReal, "_output", "tmp"));
    assert.match(values.SWIFT, /-module-cache-path .*_output\/cache\/swift-modules/);
    assert.match(values.SWIFT, /-fmodules-cache-path=.*_output\/cache\/swift-modules/);
  },
);

test(
  "macos_build_app_icon supports CAGE_BUILD_ICNS override, validates input, and emits sandbox hint on iconutil failure (#432)",
  { skip: process.platform !== "darwin" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-icns-test-"));
    const bin = path.join(root, "bin");
    const validIcns = path.join(root, "prebuilt.icns");
    const invalidIcns = path.join(root, "not-an-icns.png");
    const destIcns = path.join(root, "Cage.icns");
    const iconset = path.join(root, "Cage.iconset");
    await mkdir(bin);
    await writeFile(validIcns, Buffer.from([0x69, 0x63, 0x6e, 0x73, 0x00, 0x00, 0x00, 0x08]));
    await chmod(validIcns, 0o444);
    await writeFile(invalidIcns, "not icns data\n");
    t.after(async () => {
      await chmod(validIcns, 0o644).catch(() => {});
      await rm(root, { recursive: true, force: true });
    });

    await writeExecutable(bin, "xcrun", `echo "xcrun should not be called when CAGE_BUILD_ICNS is set" >&2; exit 99`);
    await writeExecutable(bin, "iconutil", `echo "Failed to generate ICNS." >&2; exit 1`);

    const envWithStubs = { ...process.env, PATH: `${bin}:${process.env.PATH}` };

    // 1. Valid prebuilt CAGE_BUILD_ICNS succeeds without invoking xcrun/iconutil, and output is writable.
    const ok = runBash(`source "${buildEnvScript}"\nmacos_build_app_icon "${iconset}" "${destIcns}"`, {
      cwd: root,
      env: { ...envWithStubs, CAGE_BUILD_ICNS: validIcns },
    });
    assert.equal(ok.status, 0, ok.stderr);
    assert.deepEqual(await readFile(destIcns), await readFile(validIcns));
    assert.notEqual((await stat(destIcns)).mode & 0o200, 0);
    assert.match(ok.stderr, /Using prebuilt icon from CAGE_BUILD_ICNS/);

    // 2. Invalid non-icns file is rejected.
    const badMagic = runBash(`source "${buildEnvScript}"\nmacos_build_app_icon "${iconset}" "${destIcns}"`, {
      cwd: root,
      env: { ...envWithStubs, CAGE_BUILD_ICNS: invalidIcns },
    });
    assert.notEqual(badMagic.status, 0);
    assert.match(badMagic.stderr, /not a valid Apple \.icns file/);

    // 3. Missing file is rejected.
    const missing = runBash(`source "${buildEnvScript}"\nmacos_build_app_icon "${iconset}" "${destIcns}"`, {
      cwd: root,
      env: { ...envWithStubs, CAGE_BUILD_ICNS: path.join(root, "missing.icns") },
    });
    assert.notEqual(missing.status, 0);
    assert.match(missing.stderr, /does not point to a readable \.icns file/);

    // 4. When CAGE_BUILD_ICNS is unset and iconutil fails, print actionable sandbox hint.
    await writeExecutable(bin, "xcrun", `mkdir -p "$4"`);
    const envNoOverride = { ...envWithStubs };
    delete envNoOverride.CAGE_BUILD_ICNS;
    const iconutilFail = runBash(`source "${buildEnvScript}"\nmacos_build_app_icon "${iconset}" "${destIcns}"`, {
      cwd: root,
      env: envNoOverride,
    });
    assert.notEqual(iconutilFail.status, 0);
    assert.match(iconutilFail.stderr, /sandbox_apply/);
    assert.match(iconutilFail.stderr, /CAGE_BUILD_ICNS/);
  },
);

test(
  "test-account-device.sh and test-app-updates.sh fall back cleanly when TMPDIR is unwritable (#432)",
  { skip: process.platform !== "darwin" || process.getuid?.() === 0 },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-test-scripts-sandbox-"));
    const workspace = path.join(root, "repo");
    const readonlyTmp = path.join(root, "readonly-tmp");
    const bin = path.join(root, "bin");
    await mkdir(path.join(workspace, "scripts"), { recursive: true });
    await mkdir(readonlyTmp, { recursive: true });
    await mkdir(bin, { recursive: true });
    await chmod(readonlyTmp, 0o555);
    t.after(async () => {
      await chmod(readonlyTmp, 0o755).catch(() => {});
      await rm(root, { recursive: true, force: true });
    });

    for (const file of ["macos-build-env.sh", "test-account-device.sh", "test-app-updates.sh"]) {
      await writeFile(path.join(workspace, "scripts", file), await readFile(path.join(scriptDir, file), "utf8"));
    }

    await writeExecutable(
      bin,
      "xcrun",
      `out=""
while [[ $# -gt 0 ]]; do
  if [[ "$1" == -o ]]; then shift; out="$1"; fi
  shift
done
printf '#!/bin/sh\\necho RAN:%s\\n' "$out" > "$out"
chmod +x "$out"`,
    );
    await writeExecutable(bin, "go", `if [[ "$1" == env ]]; then printf '%s\\n' "${readonlyTmp}/gocache"; exit 0; fi\necho "GO_TEST:$*"`);

    const env = { ...process.env, PATH: `${bin}:${process.env.PATH}`, TMPDIR: readonlyTmp };
    delete env.CAGE_BUILD_TMPDIR;

    const acct = spawnSync("/bin/bash", [path.join(workspace, "scripts/test-account-device.sh")], {
      cwd: workspace,
      env,
      encoding: "utf8",
    });
    assert.equal(acct.status, 0, acct.stderr);
    assert.match(acct.stdout, /RAN:.*_output\/tmp\/cage-account-device-tests\./);

    const upd = spawnSync("/bin/bash", [path.join(workspace, "scripts/test-app-updates.sh")], {
      cwd: workspace,
      env,
      encoding: "utf8",
    });
    assert.equal(upd.status, 0, upd.stderr);
    assert.match(upd.stdout, /RAN:.*_output\/tmp\/cage-app-updates-tests\./);
    assert.match(upd.stdout, /GO_TEST:test \.\/internal\/appupdate/);
  },
);
