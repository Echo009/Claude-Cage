import { clientAction, fileDestination, fileSource, remoteFilePaths } from "./file-directory-state.mjs";
import { isClientProjectPath } from "./workspace-state.mjs";

const files = "/file-directory";
const client = "/client/project-shares/files";

// Keep client-only authorization out of the remote workbench. There is
// deliberately no second route to try when the owning side rejects a file.
export function directoryRequests(post, remote) {
  const local = async (item, action) => {
    if (!item.host_path || !item.version) return;
    if (!remote) return (await post(files + "/host", { action, ...fileSource(item) })).path;
    if (!item.host_version || !isClientProjectPath(item.mount)) return;
    const reply = await post(client, clientAction(item, action));
    const entry = reply[item.path];
    if (entry?.version === item.host_version) return entry.path;
  };
  const checkClient = async item => {
    if (remote && isClientProjectPath(item.mount) && (!item.host_path || await local(item, "check") !== item.host_path))
      throw new Error("文件已移动、删除或无法访问");
  };
  return {
    async list({ directory, cursor, query, workspace, sort, desc }) {
      const reply = await post(files, { action: "list", directory, cursor, query, workspace, sort, desc });
      return remote ? remoteFilePaths(reply, paths => post(client, { action: "list", paths })) : reply;
    },
    async host(item, action) {
      const path = await local(item, action);
      if (!path || path !== item.host_path) throw new Error("文件已移动、删除或无法访问");
      return path;
    },
    async save(directory, item, name) {
      if (!item) {
        if (remote && isClientProjectPath(directory.mount))
          return post(client, clientAction(directory, "mkdir", name));
        return post(files, { action: "mkdir", ...fileDestination(directory), name });
      }
      if (remote && isClientProjectPath(item.mount))
        return post(client, clientAction(item, "rename", name));
      return post(files, { action: "rename", ...fileSource(item), name });
    },
    async copy(source, directory) {
      await checkClient(source);
      if (remote && isClientProjectPath(directory.mount))
        return post(client, { ...clientAction(directory, "copy"), ...fileSource(source) });
      return post(files, { action: "copy", ...fileSource(source), ...fileDestination(directory) });
    },
  };
}
