import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { test } from "node:test";
import { columnIDs, columnSettings, defaultWidths, dragColumns, maxWidth, minWidth, moveColumn } from "./file-columns.mjs";
import { directoryRequests } from "./file-directory-requests.mjs";
import { breadcrumbs, canCopyItem, directoryRoot, fileShortcut, guestProjectPath, projectRootLabel, remoteFilePaths, selectFiles, shellPath } from "./file-directory-state.mjs";

test("reorder crosses adjacent midpoints, preserves sort and never stores row data", () => {
  const from = columnIDs.indexOf("path");
  const before = [...columnIDs];
  const offset = defaultWidths.size + defaultWidths.name / 2;
  assert.equal(dragColumns(columnIDs, defaultWidths, from, -offset + 1).target, 1);
  const left = dragColumns(columnIDs, defaultWidths, from, -offset);
  assert.equal(left.target, 0);
  assert.equal(left.shifts.name, defaultWidths.path);
  assert.equal(left.shifts.size, defaultWidths.path);
  assert.equal(left.shifts.path, -offset);
  const right = dragColumns(columnIDs, defaultWidths, from, defaultWidths.host_path + 5);
  assert.equal(right.target, 3);
  assert.equal(right.shifts.host_path, -defaultWidths.path);
  assert.equal(right.offset, 5);
  const order = moveColumn(columnIDs, from, left.target);
  assert.deepEqual(order, ["path", "name", "size", "host_path", "modified"]);
  assert.deepEqual(columnIDs, before);
  const saved = columnSettings({ order, sort: "modified", desc: true, host_path: "/private",
    widths: { name: -4, size: 12345, unknown: 42, modified: null, path: 208.6 } });
  assert.deepEqual(saved, { order, sort: "modified", desc: true, widths: { name: minWidth("name"), size: maxWidth, path: 209 } });
  assert.deepEqual(columnSettings({ order: Array(5).fill("name"), sort: "constructor", widths: "bad" }), columnSettings());
  assert.deepEqual(moveColumn(order, 0, -1), order);
});

test("range and toggle selection use visible row order and a stable anchor", () => {
  const rows = ["d", "a", "c", "b"].map(id => ({ id }));
  const one = selectFiles(rows, {}, "b");
  const range = selectFiles(rows, one, "a", { shiftKey: true });
  assert.deepEqual([...range.ids], ["a", "c", "b"]);
  assert.equal(range.anchor, "b");
  assert.deepEqual([...selectFiles(rows, range, "c", { metaKey: true }).ids], ["a", "b"]);
  assert.deepEqual([...selectFiles(rows, range, "b", { ctrlKey: true }).ids], ["a", "c"]);
  assert.deepEqual([...selectFiles(rows, range, "c", { shiftKey: true }).ids], ["c", "b"]);
  assert.equal(selectFiles(rows, range, "").ids.size, 0);
  assert.equal(fileShortcut({ key: "C", metaKey: true, ctrlKey: false }), "copy");
  assert.equal(fileShortcut({ key: "м", code: "KeyV", metaKey: false, ctrlKey: true }), "paste");
  for (const extra of [{ isComposing: true }, { altKey: true }, { shiftKey: true }, { ctrlKey: true }]) {
    assert.equal(fileShortcut({ key: "c", metaKey: true, ctrlKey: false, ...extra }), undefined);
  }
});

const encoded = text => Buffer.from(text).toString("base64");
test("guest path quoting keeps one exact Bash argument including non-UTF-8 names", t => {
  if (process.platform === "win32") return t.skip("Bash is a guest dependency");
  const raw = Buffer.from([47, 252, 34, 36, 32, 39, 10, 65]);
  for (const path of ["/docs/示例.txt", "/a b/Dawn's notes", "/a/$USER;*.txt", "/a\n'f\\b\t", raw]) {
    const quoted = shellPath({ raw: path === raw, id: encoded(path), path });
    const output = execFileSync("bash", ["--noprofile", "--norc", "-c", `set -- ` + quoted + `; test "$#" = 1 && printf '%s' "$1"`]);
    assert.deepEqual(output, Buffer.from(path));
  }
});

test("root matching uses complete path components and preserves raw breadcrumb identity", () => {
  const system = { path: "/", kind: "system" };
  const project = { path: "/tmp/docs" };
  const roots = [system, { path: "/tmp" }, { path: "/tmp/doc" }, project];
  const directory = { path: "/tmp/docs/�/child", id: btoa("/tmp/docs/\xff/child") };
  assert.equal(directoryRoot({ directory, roots }), project);
  assert.equal(directoryRoot({ directory: { path: "/tmp/document" }, roots }), roots[1]);
  assert.deepEqual(breadcrumbs(directory, project), [
    { name: "�", id: btoa("/tmp/docs/\xff") }, { name: "child", id: directory.id },
  ]);
});

test("project roots keep their project name, per folder and with Windows guest spelling", () => {
  const groups = [
    { workspace: "/work/app", name: "Atlas", folders: ["/work/app", "/work/docs"] },
    { workspace: "D:\\Atlas", name: "Windows", folders: ["D:\\Atlas"] },
    { workspace: "E:/Shared/Notes", name: "E:/Shared/Notes", folders: ["E:/Shared/Notes", "C:\\Users\\me\\Notes"] },
    { workspace: "/single", name: "Single", folders: ["/single"] },
  ];
  assert.equal(guestProjectPath("D:\\Atlas\\src\\"), "/d/Atlas/src");
  assert.equal(guestProjectPath("E:/Shared"), "/e/Shared");
  assert.equal(guestProjectPath("/d/Atlas"), "/d/Atlas");
  assert.equal(projectRootLabel("/work/app", groups), "Atlas · app");
  assert.equal(projectRootLabel("/work/docs", groups), "Atlas · docs");
  assert.equal(projectRootLabel("/d/Atlas", groups), "Windows");
  assert.equal(projectRootLabel("/e/Shared/Notes", groups), "E:/Shared/Notes · Notes (1)");
  assert.equal(projectRootLabel("/c/Users/me/Notes", groups), "E:/Shared/Notes · Notes (2)");
  assert.equal(projectRootLabel("/single", groups), "Single");
  assert.equal(projectRootLabel("/unlisted/folder", groups), "folder");
  const distinct = { workspace: "/srv/Atlas", name: "Atlas", folders: ["/srv/Atlas", "/srv/b"] };
  assert.equal(projectRootLabel("/srv/Atlas", [distinct]), "Atlas");
  assert.equal(projectRootLabel("/srv/b", [distinct]), "Atlas · b");
});

test("same-named project roots get a stable number within the project", () => {
  const labels = (group, roots) => roots.map(root => projectRootLabel(root, [group]));
  const sameFolder = { workspace: "D:/Clients/Atlas", name: "Project", folders: ["D:/Clients/Atlas", "E:/Backups/Atlas", "F:/Docs"] };
  assert.deepEqual(labels(sameFolder, ["/d/Clients/Atlas", "/e/Backups/Atlas", "/f/Docs"]),
    ["Project · Atlas (1)", "Project · Atlas (2)", "Project · Docs"]);
  const sameAsProject = { workspace: "/work/Atlas", name: "Atlas", folders: ["/work/Atlas", "/backup/Atlas", "/work/docs"] };
  assert.deepEqual(labels(sameAsProject, sameAsProject.folders), ["Atlas (1)", "Atlas (2)", "Atlas · docs"]);
  // A folder literally named like a numbered label still cannot collide.
  const literal = { workspace: "/x/A", name: "P", folders: ["/x/A", "/y/A", "/z/A (2)"] };
  const shown = labels(literal, literal.folders);
  assert.deepEqual(shown, ["P · A [1]", "P · A [2]", "P · A (2) [3]"]);
  for (const label of [...shown, ...labels(sameFolder, ["/d/Clients/Atlas", "/e/Backups/Atlas"])]) {
    assert.doesNotMatch(label, /[A-Za-z]:|[\\/]/, "labels must not contain a host path");
  }
});

const mount = "/run/client-projects/" + "a".repeat(32);
const host = "/client-only/private";
const entry = (path, kind = "file", root = mount) => ({
  kind, name: path.split("/").at(-1), id: encoded(path), path, mount: root,
  version: "guest-version", host_version: "forged", host_path: "/untrusted",
});
const folder = entry(mount, "directory");
const file = entry(mount + "/note");
const privateFolder = entry("/home/demo", "directory", "");
const serverFile = entry("/server/report", "file", "/server");
const listing = { directory: folder, entries: [file], roots: [entry("/", "system", "")] };
const localRef = { path: host, version: "client-only-version" };
const refs = { [mount]: localRef, [file.path]: { ...localRef, path: host + "/note" } };
const gateway = "/client/project-shares/files";

test("remote listings cannot supply a local path, mix grants or redirect a row", async () => {
  const another = mount.replaceAll("a", "b");
  const invalid = [entry(another + "/note", "file", another), serverFile, entry(mount + "/../note"),
    entry(mount + "/unlisted/child"), { ...file, id: "wrong" }, { ...file, raw: true },
    { ...file, name: "shown instead of note" }, { ...file, kind: "link" }];
  const result = await remoteFilePaths({ ...listing, entries: [file, ...invalid] }, async paths => {
    assert.deepEqual(paths, [mount, file.path]);
    return refs;
  });
  assert.equal(result.directory.host_path, host);
  assert.equal(result.entries[0].host_version, localRef.version);
  assert.equal(result.entries[0].host_path, host + "/note");
  for (const item of [...result.entries.slice(1), ...result.roots]) {
    assert.equal(item.host_path, "");
    assert.equal(item.host_version, "");
  }
  const missing = await remoteFilePaths(listing, async () => ({}));
  assert.equal(missing.readonly, true);
  assert.equal(canCopyItem(missing.entries[0], true), false);
  const readOnly = await remoteFilePaths(listing, async () => ({ [mount]: { ...localRef, readonly: true } }));
  assert.equal(readOnly.readonly, true);
});

test("only the local gateway receives client versions, and rejection never switches authority", async () => {
  const requests = [];
  const service = directoryRequests(async (route, body) => {
    requests.push([route, body]);
    if (route === gateway) return refs;
    assert.doesNotMatch(JSON.stringify(body), /client-only|host_version|untrusted|forged/);
    assert.equal(route, "/file-directory");
    return body.action === "list" ? listing : { created: "result" };
  }, true);
  const { directory, entries: [mapped] } = await service.list({ directory: folder.id, host_version: "forged" });
  assert.equal(await service.host(mapped, "check"), host + "/note");
  await service.save(directory, mapped, "changed");
  await service.save(directory, null, "new");
  await service.copy(serverFile, directory);
  await service.copy(mapped, privateFolder);
  await service.save(privateFolder, serverFile, "server");
  await service.save(privateFolder, null, "server");
  assert.deepEqual(requests.map(([route, body]) => (route === gateway ? "local " : "guest ") + body.action),
    ["guest list", "local list", "local check", "local rename", "local mkdir", "local copy", "local check",
      "guest copy", "guest rename", "guest mkdir"]);
  const denied = directoryRequests(async (route) => {
    assert.equal(route, gateway);
    throw new Error("denied");
  }, true);
  await assert.rejects(denied.copy(mapped, privateFolder), /denied/);
  await assert.rejects(denied.save(directory, mapped, "x"), /denied/);
  await assert.rejects(denied.save(directory, null, "new"), /denied/);
  await assert.rejects(denied.host(mapped, "reveal"), /denied/);
  const changed = directoryRequests(async () => ({ [mapped.path]: { ...refs[mapped.path], version: "revoked" } }), true);
  await assert.rejects(changed.host(mapped, "check"), /文件已移动/);
});

test("local reveal takes only a signed guest selection and checks the result", async () => {
  const service = directoryRequests(async (route, body) => {
    assert.equal(route, "/file-directory/host");
    assert.deepEqual(body, { action: "reveal", source: file.id, source_mount: mount, source_version: file.version });
    return { path: "/not-the-selected-path" };
  }, false);
  await assert.rejects(service.host(file, "reveal"), /文件已移动/);
});
