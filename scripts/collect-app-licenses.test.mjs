import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmod, mkdir, mkdtemp, readFile, rm, stat, symlink, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { copyModuleLicenses, copyWritable, makeTreeWritable } from "./collect-app-licenses.mjs";

test("copyWritable makes a copied read-only file user-writable while leaving source untouched", async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), "cage-licenses-file-"));
  const source = path.join(root, "LICENSE");
  const destination = path.join(root, "out", "LICENSE");
  t.after(async () => {
    await chmod(source, 0o644).catch(() => {});
    await rm(root, { recursive: true, force: true });
  });

  await writeFile(source, "MIT License\n");
  await chmod(source, 0o444);
  await mkdir(path.dirname(destination), { recursive: true });

  copyWritable(source, destination);

  assert.equal(await readFile(destination, "utf8"), "MIT License\n");
  if (process.platform !== "win32") {
    assert.equal((await stat(source)).mode & 0o777, 0o444);
    assert.equal((await stat(destination)).mode & 0o777, 0o644);
  }
  await writeFile(destination, "updated\n");
});

test("copyWritable recursively makes read-only trees writable and can overwrite read-only destinations", async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), "cage-licenses-tree-"));
  const sourceDir = path.join(root, "src");
  const nestedDir = path.join(sourceDir, "nested");
  const nestedFile = path.join(nestedDir, "NOTICE");
  const destinationDir = path.join(root, "dest");
  t.after(async () => {
    await chmod(sourceDir, 0o755).catch(() => {});
    await chmod(nestedDir, 0o755).catch(() => {});
    await chmod(nestedFile, 0o644).catch(() => {});
    await rm(root, { recursive: true, force: true });
  });

  await mkdir(nestedDir, { recursive: true });
  await writeFile(nestedFile, "Notice text\n");
  await chmod(nestedFile, 0o444);
  await chmod(nestedDir, 0o555);

  copyWritable(sourceDir, destinationDir, { recursive: true });
  const copiedFile = path.join(destinationDir, "nested", "NOTICE");
  assert.equal(await readFile(copiedFile, "utf8"), "Notice text\n");
  if (process.platform !== "win32") {
    assert.notEqual((await stat(path.join(destinationDir, "nested"))).mode & 0o200, 0);
    assert.notEqual((await stat(copiedFile)).mode & 0o200, 0);
  }

  // Re-copying over an existing read-only destination also succeeds.
  await chmod(copiedFile, 0o444);
  copyWritable(sourceDir, destinationDir, { recursive: true });
  if (process.platform !== "win32") {
    assert.notEqual((await stat(copiedFile)).mode & 0o200, 0);
  }
});

test("makeTreeWritable skips symlinks without modifying their targets", { skip: process.platform === "win32" }, async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), "cage-licenses-symlink-"));
  const outside = path.join(root, "outside-readonly");
  const tree = path.join(root, "tree");
  t.after(async () => {
    await chmod(outside, 0o644).catch(() => {});
    await rm(root, { recursive: true, force: true });
  });

  await writeFile(outside, "do not touch\n");
  await chmod(outside, 0o444);
  await mkdir(tree);
  await symlink(outside, path.join(tree, "link"));

  makeTreeWritable(tree);
  assert.equal((await stat(outside)).mode & 0o777, 0o444);
});

test("copyModuleLicenses copies read-only Go module cache licenses as user-writable files", async (t) => {
  const root = await mkdtemp(path.join(os.tmpdir(), "cage-licenses-modcache-"));
  const modDir = path.join(root, "gomodcache", "github.com", "example", "pkg@v1.2.3");
  const licenseFile = path.join(modDir, "LICENSE");
  const noticeFile = path.join(modDir, "NOTICE");
  const targetRoot = path.join(root, "bundle", "licenses", "tailnet-go");
  t.after(async () => {
    await chmod(modDir, 0o755).catch(() => {});
    await chmod(licenseFile, 0o644).catch(() => {});
    await chmod(noticeFile, 0o644).catch(() => {});
    await rm(root, { recursive: true, force: true });
  });

  await mkdir(modDir, { recursive: true });
  await writeFile(licenseFile, "BSD-3-Clause\n");
  await writeFile(noticeFile, "Example Notice\n");
  await chmod(licenseFile, 0o444);
  await chmod(noticeFile, 0o444);
  await chmod(modDir, 0o555);

  const notices = copyModuleLicenses(new Map([[modDir, "github.com/example/pkg@v1.2.3"]]), targetRoot);
  assert.deepEqual(notices, ["github.com/example/pkg@v1.2.3"]);
  assert.equal(await readFile(path.join(targetRoot, "NOTICE.txt"), "utf8"), "github.com/example/pkg@v1.2.3\n");

  const copiedLicense = path.join(targetRoot, "github.com/example/pkg@v1.2.3", "LICENSE");
  if (process.platform !== "win32") {
    assert.equal((await stat(copiedLicense)).mode & 0o777, 0o644);
  }
  if (process.platform === "darwin") {
    // Regression check for #591: xattr -cr must succeed without EACCES on copied licenses.
    execFileSync("xattr", ["-cr", targetRoot], { stdio: "pipe" });
  }
});
