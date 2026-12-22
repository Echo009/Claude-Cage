import { shortcutKey } from "./platform.mjs";
import { isClientProjectPath, projectName } from "./workspace-state.mjs";

export const isFolder = item => item?.kind === "directory" && !item.unavailable;

export function shellPath(item) {
  if (item.raw) {
    const octal = Array.from(atob(item.id), c => "\\" + c.charCodeAt(0).toString(8).padStart(3, "0"));
    return "$'" + octal.join("") + "'";
  }
  if (/^[\p{L}\p{M}\p{N}/._-]+$/u.test(item.path)) return item.path;
  if (/[\x00-\x1f\x7f]/u.test(item.path)) {
    return "$'" + item.path.replace(/['\\\x00-\x1f\x7f]/gu, char =>
      char === "'" || char === "\\" ? "\\" + char : "\\x" + char.charCodeAt(0).toString(16).padStart(2, "0")) + "'";
  }
  return "'" + item.path.replaceAll("'", "'\\''") + "'";
}

export function fileShortcut(event) {
  if (event.isComposing || event.altKey || event.shiftKey || event.ctrlKey === event.metaKey) return;
  const key = shortcutKey(event);
  if (key === "c") return "copy";
  if (key === "v") return "paste";
}

// A client project must have a live match on this computer. Do not
// accept host metadata, even for the current directory, from a server.
export async function remoteFilePaths(listing, request) {
  const parent = listing.directory;
  const matches = item => {
    const { path, name, mount } = item;
    if (!isClientProjectPath(mount) || mount !== parent.mount || item.raw || !item.version ||
        item.unavailable || !(item.kind === "file" || isFolder(item)) || typeof path !== "string" ||
        path.length >= 4096 || path.includes("\0") || path.includes("\\") ||
        (path !== mount && !path.startsWith(mount + "/"))) return false;
    const parts = path.slice(1).split("/");
    if (parts.at(-1) !== name || parts.some(part => !part || part === "." || part === "..")) return false;
    const bytes = new TextEncoder().encode(path);
    return bytes.length < 4096 && btoa(String.fromCharCode(...bytes)) === item.id;
  };
  const valid = isFolder(parent) && matches(parent);
  const eligible = item => valid && (item === parent || item.path === parent.path + "/" + item.name && matches(item));
  const items = [listing.directory, ...listing.entries];
  const paths = items.filter(eligible).map(item => item.path);
  const local = paths.length ? await request(paths) : {};
  const mapped = item => {
    const ref = eligible(item) && Object.hasOwn(local, item.path) && local[item.path];
    return { ...item, host_path: ref?.version ? ref.path : "", host_version: ref?.version || "",
      host_readonly: Boolean(ref?.readonly) };
  };
  const directory = mapped(listing.directory);
  return { ...listing, directory, entries: listing.entries.map(mapped),
    readonly: listing.readonly || directory.host_readonly ||
      (isClientProjectPath(directory.mount) && !directory.host_version),
    roots: listing.roots.map(item => ({ ...item, host_path: "", host_version: "" })) };
}

// Construct each request from an allowlist. The local version and host
// path are never parameters of a workbench (possibly remote) command.
export const fileSource = item => ({ source: item.id, source_mount: item.mount, source_version: item.version });
export const fileDestination = item => ({ directory: item.id, mount: item.mount, directory_version: item.version });
export const clientAction = (item, action, name) => ({
  action, paths: [item.path], version: item.version, host_version: item.host_version, name,
});

export function canCopyItem(item, remote) {
  return Boolean(item?.version) && (item.kind === "file" || isFolder(item)) &&
    (!remote || !isClientProjectPath(item.mount) || Boolean(item.host_version));
}

export function selectFiles(entries, current, id, { shiftKey, metaKey, ctrlKey } = {}) {
  const toggle = metaKey || ctrlKey;
  const anchor = entries.findIndex(item => item.id === current.anchor);
  const index = entries.findIndex(item => item.id === id);
  if (shiftKey && anchor >= 0 && index >= 0) {
    const range = entries.slice(Math.min(anchor, index), Math.max(anchor, index) + 1);
    return { anchor: current.anchor, focus: id, ids: new Set([...(toggle ? current.ids : []), ...range.map(item => item.id)]) };
  }
  const ids = new Set(toggle ? current.ids : []);
  if (ids.has(id)) ids.delete(id);
  else if (id) ids.add(id);
  return { anchor: id, focus: id, ids };
}

// Project groups list host folders; a listing names their guest mounts.
// A Windows folder D:\Atlas is mounted as /d/Atlas (paths.Guest).
export function guestProjectPath(folder) {
  const drive = /^([A-Za-z]):(?=[\\/]|$)/.exec(folder || "");
  if (!drive) return folder;
  return ("/" + drive[1].toLowerCase() + folder.slice(2).replaceAll("\\", "/")).replace(/\/+/g, "/").replace(/(.)\/$/, "$1");
}

// Every folder of a multi-folder project is its own root. Keep the project
// name, but say which folder, so the roots remain distinguishable. Folders
// with the same name are numbered in project order; no host path is shown.
export function projectRootLabel(root, groups = []) {
  const same = folder => folder === root || guestProjectPath(folder) === root;
  const group = groups.find(item => item.folders?.some(same));
  if (!(group?.folders.length > 1)) return projectName(group?.folders.find(same) ?? root, groups);
  const short = group.folders.map(folder => {
    const name = projectName(folder, groups);
    const base = folder.split(/[\\/]/).filter(Boolean).at(-1);
    return base && base !== name ? `${name} · ${base}` : name;
  });
  const repeated = (labels, label) => labels.indexOf(label) !== labels.lastIndexOf(label);
  let labels = short.map((label, index) => repeated(short, label)
    ? `${label} (${short.slice(0, index + 1).filter(other => other === label).length})` : label);
  // A folder can itself be named like a numbered label. The position within
  // the project is then appended to every label, which is always unique.
  if (labels.some(label => repeated(labels, label))) labels = short.map((label, index) => `${label} [${index + 1}]`);
  return labels[group.folders.findIndex(same)];
}

export function directoryRoot({ directory, roots }) {
  return roots.reduce((best, root) =>
    (directory.path === root.path || directory.path.startsWith(root.path + "/")) &&
    root.path.length > best.path.length ? root : best, roots.find(root => root.kind === "system"));
}

// Preserve the raw bytes in a breadcrumb, including non-UTF-8 ancestors.
export function breadcrumbs(directory, root) {
  const bytes = atob(directory.id);
  const parts = bytes.split("/");
  const names = directory.path.split("/");
  const start = root.path === "/" ? 1 : root.path.split("/").length;
  const trail = [];
  for (let index = start; index < parts.length; index++) {
    if (parts[index]) trail.push({ name: names[index], id: btoa(parts.slice(0, index + 1).join("/")) });
  }
  return trail;
}
