"""Exercise focus changes, key delivery and the socket without a desktop."""
import ast
import json
import os
import re
import secrets
import socket
import socketserver
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from unittest.mock import Mock

try:
    from gi.repository import GLib
except ImportError:
    GLib = None

can_serve = GLib is not None and hasattr(socketserver, "ThreadingUnixStreamServer")


def load_service(**overrides):
    # Exercise the real engine and socket handler without changing the system IME.
    source = Path(__file__).with_name("native-ime.py")
    module = ast.parse(source.read_text(encoding="utf-8"))
    names = {"Engine", "Handler", "apply", "snapshot", "socket_call"}
    if hasattr(socketserver, "ThreadingUnixStreamServer"):
        names.add("Server")
    module.body = [node for node in module.body if
                   isinstance(node, (ast.ClassDef, ast.FunctionDef)) and node.name in names]
    ibus = Mock(Engine=object)
    ibus.ModifierType.RELEASE_MASK = 1 << 30
    scope = dict(globals(), active=None, IBus=ibus, send_probe=Mock(),
                 limit=32768, probe_wait=0.3, probe_key=0xffd5)
    exec(compile(module, str(source), "exec"), scope)
    scope.update(overrides)
    return scope


class NativeInputTest(unittest.TestCase):
    @unittest.skipUnless(sys.platform == "linux", "Linux AF_UNIX and /proc descriptor paths")
    def test_long_profile_socket_reaches_relay(self):
        class Echo(socketserver.StreamRequestHandler):
            def handle(self):
                self.wfile.write(self.rfile.readline())

        scope = load_service()
        with tempfile.TemporaryDirectory() as root:
            home = Path(root) / ("u" * 32) / ".local/share/desktop-profiles" / ("a" * 24) / "home"
            path = home / ".cache/input-method/input.sock"
            path.parent.mkdir(parents=True, mode=0o700)
            self.assertGreater(len(os.fsencode(path)), 107)
            with scope["Server"](str(path), Echo) as server:
                self.assertTrue(path.is_socket())
                server.timeout = 3
                worker = threading.Thread(target=server.handle_request)
                worker.start()
                try:
                    result = subprocess.run(
                        [sys.executable, "-I", str(Path(__file__).with_name("native-ime.py")), "--relay"],
                        input=b'{"mode":"status"}\n', stdout=subprocess.PIPE, check=True,
                        env={"HOME": str(home)}, timeout=5)
                    self.assertEqual(result.stdout, b'{"mode":"status"}\n')
                finally:
                    worker.join(4)

    def test_focused_field_answers_without_another_timer_tick(self):
        loop = Mock()
        scope = load_service(GLib=loop)
        engine = scope["active"] = scope["Engine"]()
        engine.context = "current"

        def deliver(start, priority):
            start()
            # The input method answers immediately. No timer has fired yet.
            engine.do_process_key_event(scope["probe_key"], 0, 0)

        loop.idle_add.side_effect = deliver
        request = Mock()
        request.rfile.readline.return_value = b'{"mode":"status"}\n'
        scope["Handler"].handle(request)
        self.assertEqual(json.loads(request.wfile.write.call_args.args[0]),
                         {"available": True, "context": "current", "rect": None})

    def test_concurrent_requests_and_late_release_after_focus_change(self):
        loop = Mock()
        scope = load_service(GLib=loop)
        engine = scope["active"] = scope["Engine"]()
        engine.update_preedit_text = Mock()
        key = scope["probe_key"]
        answers = []
        engine.probe(answers.append)
        engine.probe(answers.append)
        scope["send_probe"].assert_called_once()
        self.assertTrue(engine.do_process_key_event(key, 0, 0))
        self.assertEqual(answers, [True, True])

        engine.probe(answers.append)
        engine.do_focus_in_id("/other", "editor")
        self.assertEqual(answers, [True, True, False])
        engine.probe(answers.append)
        self.assertTrue(engine.do_process_key_event(key, 0, scope["IBus"].ModifierType.RELEASE_MASK))
        self.assertEqual(answers, [True, True, False])
        # No new press arrived. The new field must still time out.
        loop.timeout_add.call_args.args[1]()
        self.assertEqual(answers, [True, True, False, False])

    @unittest.skipUnless(can_serve, "requires GLib and Unix domain sockets")
    def test_busy_loop_still_delivers_text(self):
        committed = []

        def apply(value):
            committed.append(value["text"])
            return {"available": True}

        scope = load_service(send_probe=None, apply=apply)
        loop = GLib.MainLoop()
        # A continuously ready, normal-priority source models a busy UI.
        busy = GLib.idle_add(lambda: True, priority=GLib.PRIORITY_DEFAULT)
        worker = threading.Thread(target=loop.run, daemon=True)
        worker.start()
        try:
            with tempfile.TemporaryDirectory() as root:
                path = str(Path(root) / "input.sock")
                with scope["Server"](path, scope["Handler"]) as server:
                    for text in ["a", "中文", "!"]:
                        with socket.socket(socket.AF_UNIX) as client:
                            client.settimeout(3)
                            client.connect(path)
                            client.sendall((json.dumps({"mode": "commit", "text": text}) + "\n").encode())
                            server.handle_request()
                            with client.makefile("rb") as response:
                                self.assertEqual(json.loads(response.readline()), {"available": True})
            self.assertEqual(committed, ["a", "中文", "!"])
        finally:
            GLib.source_remove(busy)
            loop.quit()
            worker.join(3)


if __name__ == "__main__":
    unittest.main()
