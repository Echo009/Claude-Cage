"""Run on an isolated Linux X display with Openbox, Firefox ESR and Node."""
import http.server
import json
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest


class Page(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.end_headers()
        self.wfile.write(("<title>Sample " + self.path[1:] + "</title><body style=background:#123456>ok").encode())


class BrowserControls(unittest.TestCase):
    def setUp(self):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Page)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.runtime = Path(directory.name)

    def open(self, address):
        with socket.socket(socket.AF_UNIX) as sock:
            sock.settimeout(20)
            sock.connect(str(self.runtime / "account-browser.sock"))
            sock.sendall(address.encode())
            sock.shutdown(socket.SHUT_WR)
            self.assertEqual(sock.recv(1), b"1")

    def command(self, action, tab="", url=""):
        message = json.dumps({"action": action, "id": tab, "url": url})
        self.viewer.sendall((message + "\n").encode())

    def wait(self, matches):
        deadline = time.monotonic() + 8
        while time.monotonic() < deadline:
            line = self.stream.readline()
            self.assertTrue(line)
            self.assertNotIn("private-value", line)
            state = json.loads(line)
            self.assertNotIn("error", state)
            active = next((t for t in state["tabs"] if t["id"] == state["active"]), {})
            if matches(state, active):
                return state
        self.fail("Firefox did not show the expected page")

    def check_viewport(self):
        # Measure the client area inside the window, excluding WM decorations.
        # A second toolbar would paint over the page at this location.
        from Xlib import X, display
        x = display.Display()
        try:
            root = x.screen().root
            atom = x.intern_atom("_NET_ACTIVE_WINDOW")
            window = x.create_resource_object("window", root.get_full_property(atom, X.AnyPropertyType).value[0])
            for _ in range(50):
                pixel = window.get_image(120, 12, 1, 1, X.ZPixmap, 0xffffff).data
                if int.from_bytes(pixel, sys.byteorder) & 0xffffff == 0x123456:
                    return
                time.sleep(.05)
            self.fail("Firefox toolbars obscure the top of the page")
        finally:
            x.close()

    def exercise(self, mode):
        opener = Path(__file__).with_name("desktop-auth-browser.py")
        process = subprocess.Popen(
            [sys.executable, "-I", str(opener), "--serve-tabs", mode],
            env=dict(os.environ, HOME=str(self.runtime), XDG_RUNTIME_DIR=str(self.runtime)),
        )
        try:
            for _ in range(100):
                if (self.runtime / "account-browser.sock").exists():
                    break
                time.sleep(0.05)
            self.open(self.url + "/one")
            with socket.socket(socket.AF_UNIX) as self.viewer:
                self.viewer.settimeout(8)
                self.viewer.connect(str(self.runtime / "tabs.sock"))
                with self.viewer.makefile(encoding="utf8") as self.stream:
                    initial = self.wait(lambda _, tab: tab.get("title") == "Sample one")
                    self.check_viewport()
                    first = initial["active"]
                    self.command("home", first, self.url + "/wrong")
                    self.command("new", url=self.url + "/two")
                    second = self.wait(lambda _, tab: tab.get("title") == "Sample two")["active"]
                    self.assertNotEqual(first, second)
                    self.command("select", first)
                    self.wait(lambda _, tab: tab.get("id") == first)
                    self.command("navigate", first, self.url + "/three")
                    self.wait(lambda _, tab: tab.get("title") == "Sample three")
                    self.command("back", first)
                    self.wait(lambda _, tab: tab.get("title") == "Sample one")
                    self.command("close", second)
                    self.wait(lambda state, _: len(state["tabs"]) == len(initial["tabs"]))
                    if mode == "start":
                        self.command("desktop", first)
                        self.wait(lambda state, _: not state["tabs"])
                        self.open("")
                        self.wait(lambda _, tab: tab.get("id") == first)
                    for action, page in (("new", "newtab"), ("downloads", "downloads"),
                                         ("extensions", "addons"), ("privacy", "preferences#privacy"),
                                         ("general", "preferences")):
                        self.command(action, first)
                        try:
                            current = self.wait(lambda _, tab: tab.get("url") == "about:" + page and tab["id"] != first)
                        except TimeoutError:
                            self.fail(f"Firefox did not activate about:{page}")
                        if action == "new":
                            self.command("home", current["active"], self.url + "/home")
                            self.wait(lambda _, tab: tab.get("title") == "Sample home")
                    self.open(self.url + "/callback?code=private-value")
                    self.wait(lambda _, tab: tab.get("url") == self.url + "/callback")
        finally:
            process.terminate()
            process.wait(timeout=10)
        self.assertFalse((self.runtime / "tabs.sock").exists())

    def test_browser(self):
        self.exercise("browser")

    def test_shared_desktop(self):
        self.exercise("start")


if __name__ == "__main__":
    unittest.main()
