"""A single bounded workbench action, as the guest's ordinary SSH user."""
import base64
import ctypes
import errno
import hashlib
import heapq
import json
import os
import re
import shutil
import stat
import sys
from contextlib import contextmanager

PAGE = 100
PATH_LIMIT = 4096
DIRECTORY = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC


def encode(value):
    # Keep names that cannot be represented by a JSON string addressable.
    return base64.b64encode(value).decode("ascii")


def mounts():
    result = {}
    with open("/proc/self/mountinfo", "rb") as table:
        for line in table:
            fields = line.split()
            mount = re.sub(rb"\\([0-7]{3})", lambda m: bytes([int(m[1], 8)]), fields[4])
            result[mount] = (int(fields[0]), fields[fields.index(b"-") + 1], b"ro" in fields[5].split(b","))
    return result


def mount_id(fd):
    with open("/proc/self/fdinfo/%d" % fd, "rb") as stream:
        for line in stream:
            if line.startswith(b"mnt_id:"):
                return int(line.split()[1])
    raise PermissionError()


def within(value, root):
    return value == root or value.startswith(root.rstrip(b"/") + b"/")


def location(value, table):
    return max((root for root in table if within(value, root)), key=len)


def mount_key(folder):
    return hashlib.sha256(folder).hexdigest()


def shares(request, table):
    roots = {}
    mounted = {mount_key(root): root for root, (_, kind, _) in table.items() if kind in (b"fuse.sshfs", b"virtiofs")}
    for key in request["projects"]:
        root = mounted.get(key)
        if root and table[root][1] == b"fuse.sshfs":
            roots[root] = root
    transfer = mounted.get(request["transfer"])
    if not transfer:
        return roots
    downloads = os.path.join(transfer, b"Downloads")
    if downloads not in table and not os.path.islink(downloads) and os.path.isdir(downloads):
        roots[downloads] = transfer
    return roots


def mounted_path(value, table, roots):
    mount = location(value, table)
    return next((root for root, target in roots.items() if target == mount and within(value, root)), b"")


@contextmanager
def directory_fd(directory):
    # All writes use these descriptors, never a re-resolved host path.
    fd = os.open(b"/", os.O_PATH | DIRECTORY)
    try:
        for part in directory.split(b"/")[1:]:
            if not part:
                continue
            if part in (b".", b".."):
                raise ValueError()
            child = os.open(part, os.O_PATH | DIRECTORY, dir_fd=fd)
            os.close(fd)
            fd = child
        yield fd
    finally:
        os.close(fd)


def identity(info, parent, mid):
    # A directory's mtime changes on every successful paste into it.
    values = (mid, parent.st_dev, parent.st_ino, info.st_dev, info.st_ino, info.st_mode)
    if not stat.S_ISDIR(info.st_mode):
        values += (info.st_ctime_ns, info.st_size)
    return hashlib.sha256(repr(values).encode()).hexdigest()[:32]


def directory_identity(fd):
    return identity(os.fstat(fd), os.stat(b"..", dir_fd=fd), mount_id(fd))


def page(folder, fd, request, table, roots):
    query = request.get("query", "").casefold()
    cursor = request.get("cursor")
    order = request.get("sort", "name")
    reverse = request.get("desc", False)

    def key(name, value):
        return value, os.fsdecode(name).casefold(), name

    after = None
    if cursor:
        value, name = cursor.split(":", 1)
        after = key(base64.b64decode(name, validate=True), int(value))

    def candidates():
        with os.scandir(b"/proc/self/fd/%d" % fd) as stream:
            for entry in stream:
                if query and query not in os.fsdecode(entry.name).casefold():
                    continue
                value = 0
                if order in ("size", "modified"):
                    try:
                        info = entry.stat(follow_symlinks=False)
                        if order == "size":
                            value = info.st_size if stat.S_ISREG(info.st_mode) else -1
                        else:
                            value = info.st_mtime_ns
                    except OSError:
                        value = -1
                item = key(entry.name, value)
                if after is None or (item < after if reverse else item > after):
                    yield item

    # Bound memory even for a very large directory. Only size/time sorts
    # need metadata for rows outside the requested page.
    keys = (heapq.nlargest if reverse else heapq.nsmallest)(PAGE + 1, candidates())
    result = []
    parent, mid = os.fstat(fd), mount_id(fd)
    for _, _, name in keys[:PAGE]:
        item = {"name": encode(name), "kind": "other"}
        try:
            info = os.stat(name, dir_fd=fd, follow_symlinks=False)
            item["modified"] = info.st_mtime_ns // 1_000_000
            full = os.path.join(folder, name)
            if stat.S_ISDIR(info.st_mode):
                item["kind"] = "directory"
            elif stat.S_ISREG(info.st_mode):
                item.update(kind="file", size=info.st_size)
            elif stat.S_ISLNK(info.st_mode):
                item["kind"] = "link"
            if full in table or full in roots:
                item["protected"] = True
            elif item["kind"] in ("file", "directory"):
                item["stamp"] = identity(info, parent, mid)
        except OSError:
            pass
        result.append(item)
    next_cursor = ""
    if len(keys) > PAGE:
        value, _, name = keys[PAGE - 1]
        next_cursor = str(value) + ":" + encode(name)
    return result, next_cursor


def require_location(value, fd, selected, table, roots, write=False):
    mid, kind, readonly = table[location(value, table)]
    if (mount_id(fd) != mid or mounted_path(value, table, roots) != os.fsencode(selected)
            or (not selected and kind not in (b"ext4", b"overlay", b"btrfs", b"xfs", b"tmpfs", b"zfs"))):
        raise PermissionError()
    # Downloads is a transfer staging area, not a writable project.
    if write and selected and roots[os.fsencode(selected)] != os.fsencode(selected):
        raise PermissionError()
    if write and (readonly or not os.access(b".", os.W_OK | os.X_OK, dir_fd=fd)):
        raise PermissionError()


def open_item(parent, name, mid):
    # Pin and classify before opening for data. Opening a device or a FIFO
    # just to discover its type can have side effects or block indefinitely.
    fd = os.open(name, os.O_PATH | os.O_NOFOLLOW, dir_fd=parent)
    try:
        info = os.fstat(fd)
        if mount_id(fd) != mid or not (stat.S_ISDIR(info.st_mode) or stat.S_ISREG(info.st_mode)):
            raise PermissionError()
        return fd, info
    except BaseException:
        os.close(fd)
        raise


def child_path(parent, name):
    if name in (b"", b".", b"..") or b"/" in name or b"\0" in name or len(name) > 255:
        raise ValueError()
    result = os.path.join(parent, name)
    if len(result) >= PATH_LIMIT:
        raise ValueError()
    return result


def rename_new(parent, name, target):
    if ctypes.CDLL(None, use_errno=True).renameat2(parent, name, parent, target, 1) == 0:
        return
    code = ctypes.get_errno()
    raise OSError(code, os.strerror(code))


def copy_item(src, info, dest, name, mid, length):
    # An interrupted transfer is identifiable by the temporary top-level
    # name. Never recursively delete a user-writable tree on failure.
    if length >= PATH_LIMIT:
        raise ValueError()
    source = "/proc/self/fd/%d" % src
    if not stat.S_ISDIR(info.st_mode):
        with open(source, "rb") as reader:
            output = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                             info.st_mode & 0o777, dir_fd=dest)
            with os.fdopen(output, "wb") as writer:
                shutil.copyfileobj(reader, writer, 1024 * 1024)
                writer.flush()
                created = os.fstat(output)
            end = os.fstat(reader.fileno())
            if end.st_size != info.st_size or end.st_ctime_ns != info.st_ctime_ns:
                raise OSError()
        return created
    os.mkdir(name, 0o700, dir_fd=dest)
    child = os.open(name, os.O_RDONLY | DIRECTORY, dir_fd=dest)
    try:
        if mount_id(child) != mount_id(dest):
            raise PermissionError()
        with os.scandir(source) as stream:
            for entry in stream:
                leaf = os.fsencode(entry.name)
                sub, meta = open_item(src, leaf, mid)
                try:
                    copy_item(sub, meta, child, leaf, mid, length + len(leaf) + 1)
                finally:
                    os.close(sub)
        if os.fstat(src).st_mtime_ns != info.st_mtime_ns:
            raise OSError()
        return os.fstat(child)
    finally:
        os.close(child)


def publish_copy(src, info, dest, directory, name, request):
    shared = bool(request.get("mount"))
    if shared:
        staging = os.fsencode(request["partial"])
        if not re.fullmatch(rb"\.cage-[0-9a-f]{32}\.part", staging):
            raise ValueError()
    else:
        staging = b".cage-" + os.urandom(16).hex().encode() + b".part"
    partial = child_path(directory, staging)
    final = child_path(directory, name)
    length = max(len(partial), len(final) + len(b" (1000)"))
    created = copy_item(src, info, dest, staging, mount_id(src), length)
    if shared:
        # SSHFS cannot express RENAME_NOREPLACE. Only the owner of the
        # pinned export can publish its previously chosen partial name.
        return {"created": encode(partial)}
    stem, ext = (name, b"") if stat.S_ISDIR(info.st_mode) else os.path.splitext(name)
    for index in range(1, 1001):
        target = name if index == 1 else stem + b" (%d)" % index + ext
        final = child_path(directory, target)
        current = os.stat(staging, dir_fd=dest, follow_symlinks=False)
        if (not os.path.samestat(current, created) or current.st_mode != created.st_mode
                or current.st_ctime_ns != created.st_ctime_ns or current.st_size != created.st_size):
            raise FileNotFoundError()
        try:
            rename_new(dest, staging, target)
            return {"created": encode(final)}
        except FileExistsError:
            continue
    raise FileExistsError()


def paste(src, info, source, request, table, roots):
    directory = base64.b64decode(request["directory"], validate=True)
    with directory_fd(directory) as dest:
        require_location(directory, dest, request.get("mount", ""), table, roots, write=True)
        if directory_identity(dest) != request["directory_stamp"]:
            raise FileNotFoundError()
        if stat.S_ISDIR(info.st_mode):
            if within(directory, source):
                raise ValueError()
            # Two exports may point at the same host directory under different
            # guest names. A bind mount may also alias an ancestor.
            if mount_id(src) != mount_id(dest):
                if (request.get("source_mount") and request.get("mount")) or info.st_dev == os.fstat(dest).st_dev:
                    raise ValueError()
            current = os.dup(dest)
            try:
                while True:
                    here = os.fstat(current)
                    if os.path.samestat(here, info):
                        raise ValueError()
                    parent = os.open(b"..", os.O_PATH | DIRECTORY, dir_fd=current)
                    os.close(current)
                    current = parent
                    if os.path.samestat(here, os.fstat(current)):
                        break
            finally:
                os.close(current)
        return publish_copy(src, info, dest, directory, os.path.basename(source), request)


def source_action(request, table, roots, home):
    source = base64.b64decode(request["source"], validate=True)
    action = request["action"]
    mount = request.get("source_mount", "")
    if source in roots or source in table or source == home:
        if action != "check" or source not in roots:
            raise PermissionError()
        # The current folder may be the mount itself. Its parent belongs
        # to a different filesystem, and is never used for this check.
        with directory_fd(source) as fd:
            require_location(source, fd, mount, table, roots)
            if request["source_stamp"] != directory_identity(fd):
                raise FileNotFoundError()
            return {"ok": True}
    parent, name = os.path.split(source)
    with directory_fd(parent) as fd:
        rename = action in ("rename", "check_rename")
        require_location(source, fd, mount, table, roots, write=rename)
        mid = mount_id(fd)
        src, info = open_item(fd, name, mid)
        try:
            owner = os.fstat(fd)
            if request["source_stamp"] != identity(info, owner, mid):
                raise FileNotFoundError()
            if (rename or action == "copy") and stat.S_ISDIR(info.st_mode) and any(
                    within(root, source) for root in (*table, *roots, home)):
                raise PermissionError()
            if action == "copy":
                return paste(src, info, source, request, table, roots)
            if not rename:
                return {"ok": True}
            if owner.st_mode & stat.S_ISVTX and os.geteuid() not in (0, info.st_uid, owner.st_uid):
                raise PermissionError()
            if action == "check_rename":
                return {"ok": True}
            target = os.fsencode(request["name"])
            final = child_path(parent, target)
            if mount:
                raise PermissionError()
            rename_new(fd, name, target)
            return {"created": encode(final)}
        finally:
            os.close(src)


def run(request):
    table = mounts()
    roots = shares(request, table)
    home = os.fsencode(os.path.expanduser("~"))
    action = request["action"]
    if action not in ("list", "mkdir"):
        return source_action(request, table, roots, home)
    directory = base64.b64decode(request.get("directory", ""), validate=True)
    if not directory:
        directory = next((root for root in roots if mount_key(root) == request.get("workspace")), home)
    if action == "list":
        directory = os.path.realpath(directory, strict=True)
    with directory_fd(directory) as fd:
        stamp = directory_identity(fd)
        if action == "mkdir":
            require_location(directory, fd, request.get("mount", ""), table, roots, write=True)
            if stamp != request["directory_stamp"]:
                raise FileNotFoundError()
            name = os.fsencode(request["name"])
            final = child_path(directory, name)
            os.mkdir(name, dir_fd=fd)
            return {"created": encode(final)}
        active = mounted_path(directory, table, roots)
        if mount_id(fd) != table[location(directory, table)][0]:
            raise FileNotFoundError()
        try:
            require_location(directory, fd, active, table, roots, write=True)
            readonly = False
        except PermissionError:
            readonly = True
        entries, cursor = page(directory, fd, request, table, roots)
        return dict(directory=encode(directory), home=encode(home), roots=list(map(encode, roots)),
                    mount=os.fsdecode(active), stamp=stamp, entries=entries, cursor=cursor, readonly=readonly)


def main():
    try:
        return run(json.load(sys.stdin))
    except FileExistsError:
        return {"error": "exists"}
    except (FileNotFoundError, NotADirectoryError):
        return {"error": "missing"}
    except PermissionError:
        return {"error": "denied"}
    except (ValueError, RecursionError, KeyError):
        return {"error": "invalid"}
    except OSError as exc:
        return {"error": "denied" if exc.errno in (errno.EROFS, errno.ELOOP) else "io"}


if __name__ == "__main__":
    print(json.dumps(main(), separators=(",", ":")))
