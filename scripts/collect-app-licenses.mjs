#!/usr/bin/env node
import { chmodSync, cpSync, lstatSync, mkdirSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { execFileSync } from "node:child_process";
import { resolve, join } from "node:path";
import { isMainModule } from "./is-main-module.mjs";

// Ensure copied license files and directories are user-writable across
// platforms. Go's GOMODCACHE stores files read-only (0444); keeping that mode
// inside a staged app bundle causes macOS xattr -cr to fail with EACCES and
// complicates cleanup on Windows/Linux as well.
export function makeTreeWritable(targetPath) {
  const stats = lstatSync(targetPath);
  if (stats.isSymbolicLink()) return;
  if (stats.isDirectory()) {
    const mode = stats.mode & 0o777;
    if ((mode & 0o700) !== 0o700) chmodSync(targetPath, mode | 0o700);
    for (const entry of readdirSync(targetPath)) {
      makeTreeWritable(join(targetPath, entry));
    }
    return;
  }
  if (stats.isFile()) {
    const mode = stats.mode & 0o777;
    if ((mode & 0o200) === 0) chmodSync(targetPath, mode | 0o200);
  }
}

export function copyWritable(source, destination, options) {
  try {
    makeTreeWritable(destination);
  } catch (error) {
    if (error?.code !== "ENOENT") throw error;
  }
  cpSync(source, destination, options);
  makeTreeWritable(destination);
}

export function copyModuleLicenses(modules, targetRoot) {
  const notices = [];
  mkdirSync(targetRoot, { recursive: true });
  for (const [dir, name] of modules) {
    const dest = join(targetRoot, name);
    const licenses = readdirSync(dir).filter(
      (file) => /^(licen[sc]e|copying|notice|patents|authors)(\.|$)/i.test(file) && statSync(join(dir, file)).isFile(),
    );
    if (!licenses.length) throw new Error(`Missing guest dependency license: ${name}`);
    mkdirSync(dest, { recursive: true });
    for (const file of licenses) copyWritable(join(dir, file), join(dest, file));
    notices.push(name);
  }
  writeFileSync(join(targetRoot, "NOTICE.txt"), notices.sort().join("\n") + "\n");
  return notices;
}

export function collectAppLicenses(target, root = resolve(import.meta.dirname, "..")) {
  if (!target) throw new Error("Usage: node scripts/collect-app-licenses.mjs <output-directory>");
  mkdirSync(target, { recursive: true });
  for (const file of ["LICENSE", "NOTICE", "THIRD_PARTY_LICENSES"]) {
    copyWritable(join(root, file), join(target, file));
  }
  copyWritable(join(root, "internal/exitpolicy/data"), join(target, "exit-country-data"), { recursive: true });
  const lock = JSON.parse(readFileSync(join(root, "ui/package-lock.json"), "utf8"));
  const notices = [];
  for (const [path, entry] of Object.entries(lock.packages)) {
    if (!path || entry.dev) continue;
    const source = join(root, "ui", path);
    const name = JSON.parse(readFileSync(join(source, "package.json"), "utf8")).name;
    const dest = join(target, "npm", name);
    const files = readdirSync(source).filter((file) => /^(licen[sc]e|copying|notice)(\.|$)/i.test(file) && statSync(join(source, file)).isFile());
    if (!files.length) throw new Error(`Missing license for ${name}@${entry.version}`);
    mkdirSync(dest, { recursive: true });
    for (const file of files) copyWritable(join(source, file), join(dest, file));
    notices.push(`${name}@${entry.version}: ${entry.license || "see license files"}`);
  }
  mkdirSync(join(target, "npm"), { recursive: true });
  writeFileSync(join(target, "npm", "NOTICE.txt"), `${notices.join("\n")}\n`);
  const novnc = join(root, "ui/vendor/novnc");
  for (const file of ["LICENSE.txt", "AUTHORS", "NOTICE.cage", "docs", "vendor/pako/LICENSE"]) {
    mkdirSync(join(target, "novnc", file.includes("/") ? file.slice(0, file.lastIndexOf("/")) : ""), { recursive: true });
    copyWritable(join(novnc, file), join(target, "novnc", file), { recursive: true });
  }
  // MPL-covered source and local modifications travel with the executable.
  copyWritable(join(root, "ui/.generated/novnc"), join(target, "novnc-source"), { recursive: true });

  // The embedded Tailscale node is a separate guest executable and module.
  // Name each module from Go's metadata rather than its cache path, which
  // differs with a custom GOMODCACHE. -buildvcs=false keeps source archives
  // without .git working while GOFLAGS stays cleared.
  const tailnetModules = new Map();
  const moduleFormat = '{{with .Module}}{{with .Replace}}{{.Dir}}{{else}}{{.Dir}}{{end}}{{"\\t"}}{{.Path}}{{"\\t"}}{{.Version}}{{end}}';
  for (const [os, arch] of [["linux", "amd64"], ["darwin", "arm64"], ["windows", "amd64"]]) {
    const lines = execFileSync("go", ["list", "-buildvcs=false", "-deps", "-f", moduleFormat, "."], {
      cwd: join(root, "tools/tailnet"), env: { ...process.env, GOOS: os, GOARCH: arch, CGO_ENABLED: "0", GOFLAGS: "" }, encoding: "utf8",
    });
    for (const line of lines.split(/\r?\n/).filter(Boolean)) {
      const [dir, path, version] = line.split("\t");
      if (!dir || !path) throw Error(`Missing guest dependency module metadata: ${line}`);
      if (resolve(dir) !== join(root, "tools/tailnet")) tailnetModules.set(dir, version ? `${path}@${version}` : path);
    }
  }
  copyModuleLicenses(tailnetModules, join(target, "tailnet-go"));
}

if (isMainModule(import.meta.url)) {
  // Collect the licenses of the packages actually shipped in the workbench.
  collectAppLicenses(process.argv[2]);
}
