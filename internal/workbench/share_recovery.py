"""Read-only preflight for a missing Lima transfer mount, run in the guest."""
import os
import sys


def check(path, processes):
    if not os.path.isabs(path) or os.path.realpath(path, strict=True) != path:
        raise ValueError("unexpected path")
    if os.path.ismount(path) or os.listdir(path):
        raise ValueError("mounted or not empty")
    # ismount alone cannot detect a bind mount on the same filesystem.
    with open("/proc/self/mountinfo", "rb") as mounts:
        escaped = os.fsencode(path)
        for char in (92, 32, 9, 10):  # backslash, space, tab and newline
            escaped = escaped.replace(bytes([char]), bytes([92]) + b"%03o" % char)
        if any(line.split()[4] == escaped for line in mounts):
            raise ValueError("already mounted")
    for pid in processes:
        if not pid.isdecimal():
            continue
        base = "/proc/" + pid
        try:
            refs = [base + "/cwd"] + [base + "/fd/" + fd for fd in os.listdir(base + "/fd")]
        except FileNotFoundError:
            continue
        for ref in refs:
            try:
                name = os.readlink(ref)
            except FileNotFoundError:
                continue
            if name == path or name.startswith(path + "/"):
                raise ValueError("in use")


if __name__ == "__main__":
    check(sys.argv[1], os.listdir("/proc"))
