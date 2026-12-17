"""Publish the workbench homepage for native account browser tabs."""
import json
import os
from pathlib import Path
import shutil
import sys
import tempfile


def publish(directory, home):
    # The workspace user owns the account sessions. Other Linux users do
    # not need the homepage, which can contain private paths or queries.
    group = int(os.environ["SUDO_GID"])
    target = directory / "new-tab.json"
    data = json.dumps({"NewTabPageLocation": home, "HomepageIsNewTabPage": True})
    if target.is_file() and target.read_text() == data and target.stat().st_gid == group:
        return
    directory.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=directory, mode="w", delete=False) as tmp:
        try:
            tmp.write(data)
            tmp.flush()
            os.fchown(tmp.fileno(), -1, group)
            os.fchmod(tmp.fileno(), 0o640)
            os.replace(tmp.name, target)
        finally:
            Path(tmp.name).unlink(missing_ok=True)


if __name__ == "__main__":
    directory = Path("/etc/chromium/policies/managed")
    if not shutil.which("chromium") and shutil.which("google-chrome-stable"):
        directory = Path("/etc/opt/chrome/policies/managed")
    publish(directory, sys.stdin.read())
