import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtemp, readFile, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { nativeCommand } from '../packaging/npm/launcher.mjs';
import { installRelease as installDebianRelease } from '../packaging/npm/linux.mjs';

async function temp(t) {
  const dir = await mkdtemp(join(tmpdir(), 'cage-npm-test-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  return dir;
}

test('compatible native install is reused offline and legacy commands remain untouched', { skip: process.platform === 'win32' }, async t => {
  const cli = join(await temp(t), 'cage');
  const native = async version => writeFile(cli, `#!/bin/sh\n[ "$#" = 1 ] && [ "$1" = version ] || exit 68\nprintf '%s\\n' "${version}"\n`, { mode: 0o700 });
  const adapter = { findInstallation: async () => cli };
  const noNetwork = () => assert.fail('unexpected download');
  await native('0.3.0');
  assert.equal(await nativeCommand('0.2.2', adapter, noNetwork), cli);
  await native('0.2.1');
  await assert.rejects(nativeCommand('0.2.1', adapter, noNetwork), /requires Cage 0\.2\.2/);
  adapter.upgradeExisting = async (_cli, old, required) => {
    assert.equal(old, '0.2.1'); assert.equal(required, '0.2.2');
    return cli;
  };
  await assert.rejects(nativeCommand('0.2.2', adapter, noNetwork), /Complete the native update/);
});

test('first run pins the tag and verifies the installed native version', { skip: process.platform === 'win32' }, async t => {
  const cli = join(await temp(t), 'cage');
  await writeFile(cli, '#!/bin/sh\nprintf "0.2.3\\n"\n', { mode: 0o700 });
  const adapter = { findInstallation: async () => null, installRelease: async () => cli };
  let tag;
  const planFor = async options => {
    tag = options.version;
    return { release: tag, unsigned: false, size: 12 };
  };
  await assert.rejects(nativeCommand('0.2.2', adapter, planFor, async plan => plan), /requested 0\.2\.2/);
  assert.equal(tag, 'v0.2.2');
});

test('Debian installation rejects a different URL or asset before authorization', async () => {
  const plan = {
    release: 'v0.2.2', platform: 'linux-amd64', asset: 'Cage-0.2.2-linux-amd64.deb',
    url: 'https://github.com/Lee-xeo/Claude-Cage/releases/download/v0.2.2/Cage-0.2.2-linux-amd64.deb',
    size: 100, sha256: 'a'.repeat(64),
  };
  for (const change of [{ url: 'file:///tmp/example.deb' }, { asset: 'other.deb' }, { size: 2 ** 31 + 1 }, { sha256: 'bad' }]) {
    await assert.rejects(installDebianRelease({ ...plan, ...change }), /Invalid official Debian release/);
  }
});

test('native handoff preserves arguments, cwd, binary stdin, stdout and exit status', async t => {
  const dir = await temp(t);
  const module = new URL('../packaging/npm/launcher.mjs', import.meta.url).href;
  const runner = join(dir, 'run.mjs');
  await writeFile(runner, `import { runNative } from ${JSON.stringify(module)}; process.exitCode = await runNative(process.execPath, process.argv.slice(2));`);
  const program = 'const fs=require("node:fs");fs.writeFileSync(1, fs.readFileSync(0));process.stderr.write(JSON.stringify([process.cwd(),...process.argv.slice(1)]));process.exitCode=23;';
  const args = ['-p', 'two words', 'quote"and*', '--'];
  const input = Buffer.from([0, 10, 255, 9]);
  const result = spawnSync(process.execPath, [runner, '-e', program, '--', ...args], { cwd: dir, input });
  assert.equal(result.status, 23);
  assert.deepEqual(result.stdout, input);
  assert.deepEqual(JSON.parse(result.stderr.toString()), [await realpath(dir), ...args]);
});

test('npm tarball contains both aliases, all platform adapters and no installation lifecycle', async () => {
  const root = fileURLToPath(new URL('..', import.meta.url));
  const pkg = JSON.parse(await readFile(join(root, 'package.json')));
  assert.equal(pkg.name, 'claude-cage');
  assert.equal(pkg.bin.cage, pkg.bin['claude-cage']);
  assert.deepEqual(Object.keys(pkg.dependencies || {}), []);
  assert.deepEqual(Object.keys(pkg.scripts || {}), []);
  for (const name of [pkg.bin.cage, 'packaging/npm/linux.mjs', 'packaging/npm/macos.mjs', 'packaging/npm/windows.mjs', 'www/public/agent-bootstrap.mjs']) {
    assert.ok(pkg.files.includes(name)); await readFile(join(root, name));
  }
});
