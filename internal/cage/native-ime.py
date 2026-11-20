#!/usr/bin/python3
"""Private IBus bridge. Text is transient and is never logged or persisted."""
import collections
import json
import os
from pathlib import Path
import re
import secrets
import socket
import socketserver
import subprocess
import sys
import threading
import time

directory = (Path('/run/cage-phone-desktop/input') if os.environ.get('CAGE_PHONE_DESKTOP_INPUT') == '1'
             else Path.home() / '.cache' / 'cage-input')
socket_path = directory / 'input.sock'
limit = 32768
probe_key = 0xffd5  # F24: consumed by this engine to refresh Chromium's caret.
RELEASE_MASK = 1 << 30  # IBus.ModifierType.RELEASE_MASK
PROBE_TIMEOUT_MS = 300


def request():
    data = sys.stdin.buffer.readline(limit + 1)
    if not data:
        raise EOFError
    if len(data) > limit or not data.endswith(b'\n'):
        raise ValueError('Invalid input request')
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(3)
        client.connect(str(socket_path))
        client.sendall(data)
        result = client.makefile('rb').readline(limit + 1)
    if len(result) > limit or not result.endswith(b'\n'):
        raise ValueError('Invalid input response')
    sys.stdout.buffer.write(result)
    sys.stdout.buffer.flush()


if __name__ == '__main__' and sys.argv[1:] == ['--request']:
    try:
        request()
    except (OSError, ValueError, EOFError):
        print('{"available":false}')
    sys.exit(0)

if __name__ == '__main__' and sys.argv[1:] == ['--relay']:
    # One authorized caller sends consecutive requests, one line each, without
    # starting a process for every caret poll. Its closed pipe ends the relay.
    while True:
        try:
            request()
        except EOFError:
            break
        except OSError:
            print('{"available":false}', flush=True)
        except ValueError:
            # The stream has no boundary to resume from.
            sys.exit(1)
    sys.exit(0)


def prepare_probe():
    # xdotool temporarily maps an absent keysym and immediately restores it.
    # GTK can then receive NoSymbol on later probes. Reserve one otherwise
    # empty keycode for this private virtual display's lifetime instead.
    try:
        mapping = subprocess.check_output(['xmodmap', '-pke'], text=True)
        empty = []
        for line in mapping.splitlines():
            match = re.fullmatch(r'keycode\s+(\d+)\s*=\s*(.*)', line)
            if not match:
                continue
            symbols = match[2].split()
            if symbols and symbols[0] == 'F24':
                return True
            if int(match[1]) >= 128 and not symbols:
                empty.append(int(match[1]))
        if not empty:
            return False
        subprocess.run(['xmodmap', '-e', f'keycode {max(empty)} = F24'],
                       check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        return True
    except (OSError, subprocess.SubprocessError):
        return False


def default_spawn_probe():
    subprocess.Popen(['xdotool', 'key', '--delay', '0', 'F24'],
                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def utf16_index(text, offset):
    if type(offset) is not int or offset < 0:
        raise ValueError('Invalid input range')
    data = text.encode('utf-16-le')
    if offset * 2 > len(data):
        raise ValueError('Invalid input range')
    return len(data[:offset * 2].decode('utf-16-le'))


def init_engine_state(engine):
    engine.context = ''
    engine.context_path = ''
    engine.session = ''
    engine.sequence = -1
    engine.rect = None
    engine.purpose = 0
    engine.probing = False
    engine.probe_seen = False
    engine.probe_ticket = None
    engine.pending_probe_releases = 0
    engine.reachable = False
    engine.updated = 0


class _Probe:
    __slots__ = ('ticket', 'engine', 'context', 'dispatch', 'timer_id', 'done')

    def __init__(self, ticket, engine, context, dispatch):
        self.ticket = ticket
        self.engine = engine
        self.context = context
        self.dispatch = dispatch
        self.timer_id = None
        self.done = False


class Bridge:
    """Coordinates engine focus/context state and serialized F24 reachability probes."""

    def __init__(self, *, probe_ready=False, probe_timeout_ms=PROBE_TIMEOUT_MS,
                 release_mask=RELEASE_MASK,
                 schedule_idle=None, timeout_add=None, source_remove=None,
                 spawn_probe=None, make_text=None,
                 attr_underline=0, attr_underline_single=1,
                 attr_background=2, attr_foreground=3, preedit_clear=0):
        self.active = None
        self.engines = []
        self.probe_ready = probe_ready
        self.probe_timeout_ms = probe_timeout_ms
        self._release_mask = release_mask
        self._schedule_idle = schedule_idle
        self._timeout_add = timeout_add
        self._source_remove = source_remove
        self._spawn_probe = spawn_probe or default_spawn_probe
        self._make_text = make_text
        self._attr_underline = attr_underline
        self._attr_underline_single = attr_underline_single
        self._attr_background = attr_background
        self._attr_foreground = attr_foreground
        self._preedit_clear = preedit_clear
        self._lock = threading.RLock()
        self._active_probe = None
        self._probe_queue = collections.deque()
        self._next_ticket = 0

    def _cancel_active_probe_locked(self, predicate):
        probe = self._active_probe
        if probe is None or probe.done or not predicate(probe):
            return
        probe.done = True
        self._active_probe = None
        timer_id = probe.timer_id
        probe.timer_id = None
        if probe.engine.probe_ticket == probe.ticket:
            probe.engine.probing = False
            probe.engine.probe_seen = False
            probe.engine.probe_ticket = None
        if timer_id is not None and self._source_remove is not None:
            try:
                self._source_remove(timer_id)
            except Exception:
                pass

        def finish_cancelled():
            probe.dispatch()
            self._start_next()
            return False

        self._schedule_idle(finish_cancelled)

    def on_focus_in(self, engine):
        with self._lock:
            if self.active is not engine:
                self._cancel_active_probe_locked(lambda probe: probe.engine is not engine)
                engine.context = secrets.token_hex(16)
                engine.rect = None
                engine.probing = False
                engine.probe_seen = False
                engine.probe_ticket = None
                engine.reachable = False
                self.active = engine

    def on_focus_in_id(self, engine, path, client):
        # A single engine can be reused for different application fields.
        with self._lock:
            path_str = str(path)
            if engine.context_path != path_str:
                self._cancel_active_probe_locked(lambda probe: probe.engine is engine)
                engine.clear()
                engine.context = secrets.token_hex(16)
                engine.rect = None
                engine.probing = False
                engine.probe_seen = False
                engine.probe_ticket = None
                engine.reachable = False
            engine.context_path = path_str
            self.on_focus_in(engine)

    def on_focus_out(self, engine):
        with self._lock:
            self._cancel_active_probe_locked(lambda probe: probe.engine is engine)
            engine.clear()
            engine.rect = None
            engine.probing = False
            engine.probe_seen = False
            engine.probe_ticket = None
            engine.pending_probe_releases = 0
            engine.reachable = False
            if self.active is engine:
                self.active = None

    def on_reset(self, engine):
        with self._lock:
            self._cancel_active_probe_locked(lambda probe: probe.engine is engine)
            engine.clear()
            engine.context = secrets.token_hex(16)
            engine.probing = False
            engine.probe_seen = False
            engine.probe_ticket = None
            engine.reachable = False

    def on_key_event(self, engine, keyval, keycode=0, state=0):
        if keyval != probe_key:
            return False
        is_release = bool(state & self._release_mask)
        ticket_to_finish = None
        with self._lock:
            if is_release:
                # Never let a trailing KeyRelease(F24) complete a queued probe;
                # consume probe-originated releases so they do not leak to Chromium.
                if engine.pending_probe_releases > 0:
                    engine.pending_probe_releases -= 1
                    return True
                return bool(engine.probing)
            probe = self._active_probe
            if (engine.probing and probe is not None
                    and not probe.done and probe.engine is engine
                    and engine is self.active and engine.context == probe.context
                    and engine.probe_ticket == probe.ticket):
                engine.pending_probe_releases += 1
                engine.probe_seen = True
                engine.reachable = True
                ticket_to_finish = probe.ticket
        if ticket_to_finish is not None:
            self._finish_probe(ticket_to_finish, seen=True, from_timeout=False)
            return True
        return False

    def snapshot(self, engine):
        if engine is None or engine is not self.active or not engine.reachable or engine.purpose in (8, 9):
            return {'available': False}
        return {'available': True, 'context': engine.context, 'rect': engine.rect}

    def apply(self, value):
        engine = self.active
        mode = value.get('mode')
        if mode in ('phone-status', 'phone-text', 'phone-char') and os.environ.get('CAGE_PHONE_DESKTOP_INPUT') == '1':
            if engine is None or not engine.reachable or not engine.context:
                return {'available': False}
            password = engine.purpose in (8, 9)
            if mode == 'phone-status':
                return {'available': True, 'context': engine.context, 'password': password}
            text = value.get('text', '')
            if engine.context != value.get('context') or not isinstance(text, str) or not text:
                return {'available': False}
            if mode == 'phone-text' and (password or len(text.encode()) > 8192):
                return {'available': False}
            if mode == 'phone-char' and (len(text) != 1 or not (' ' <= text <= '~')):
                return {'available': False}
            engine.commit_text(self._make_text(text))
            return {'available': True}
        if mode == 'status':
            if engine is not None and engine.session and value.get('session') == engine.session:
                engine.updated = time.monotonic()
            return self.snapshot(engine)
        session = value.get('session', '')
        sequence = value.get('sequence')
        if not isinstance(session, str) or not re.fullmatch('[a-f0-9]{32}', session):
            raise ValueError('Invalid input session')
        if type(sequence) is not int or sequence < 0:
            raise ValueError('Invalid input sequence')
        if mode == 'cancel':
            # Cleanup can target an older field; it must never clear a newer session.
            for old in self.engines:
                if old.session == session and sequence > old.sequence:
                    old.clear()
            return {'available': False}
        if not self.snapshot(engine)['available']:
            return {'available': False}
        if mode == 'begin':
            if value.get('context') != engine.context:
                raise ValueError('Input target changed')
            engine.clear()
            engine.session = session
            engine.sequence = sequence
            engine.updated = time.monotonic()
            return self.snapshot(engine)
        if engine.session != session or sequence <= engine.sequence:
            raise ValueError('Input session expired')
        text = value.get('text', '')
        if not isinstance(text, str) or len(text.encode('utf-8')) > 8192:
            raise ValueError('Input text too large')
        if mode == 'update':
            start = utf16_index(text, value.get('selectionStart', 0))
            end = utf16_index(text, value.get('selectionEnd', 0))
            if end < start:
                raise ValueError('Invalid input range')
            preedit = self._make_text(text)
            preedit.append_attribute(self._attr_underline, self._attr_underline_single, 0, len(text))
            if end > start:
                preedit.append_attribute(self._attr_background, 0x3584e4, start, end)
                preedit.append_attribute(self._attr_foreground, 0xffffff, start, end)
            engine.update_preedit_text_with_mode(preedit, end, bool(text), self._preedit_clear)
            engine.sequence = sequence
            engine.updated = time.monotonic()
        elif mode == 'commit':
            engine.clear()
            if text:
                engine.commit_text(self._make_text(text))
        else:
            raise ValueError('Invalid input mode')
        return self.snapshot(engine)

    def _needs_probe(self, value, engine):
        if not self.probe_ready or engine is None:
            return False
        mode = value.get('mode')
        desktop_probe = (os.environ.get('CAGE_PHONE_DESKTOP_INPUT') == '1' and
                         mode in ('phone-status', 'phone-text', 'phone-char'))
        ordinary_probe = mode in ('status', 'begin') and engine.purpose not in (8, 9)
        return desktop_probe or ordinary_probe

    def _begin_probe_locked(self, engine, dispatch):
        self._next_ticket += 1
        ticket = self._next_ticket
        probe = _Probe(ticket, engine, engine.context, dispatch)
        self._active_probe = probe
        engine.probing = True
        engine.probe_seen = False
        engine.probe_ticket = ticket
        try:
            self._spawn_probe()
        except OSError:
            self._active_probe = None
            probe.done = True
            engine.probing = False
            engine.probe_seen = False
            engine.probe_ticket = None
            engine.reachable = False

            def finish_failed():
                dispatch()
                self._start_next()
                return False

            self._schedule_idle(finish_failed)
            return

        def on_timeout():
            self._finish_probe(ticket, seen=False, from_timeout=True)
            return False

        probe.timer_id = self._timeout_add(self.probe_timeout_ms, on_timeout)

    def _finish_probe(self, ticket, seen, from_timeout=False):
        dispatch = None
        timer_to_remove = None
        with self._lock:
            probe = self._active_probe
            if probe is None or probe.done or probe.ticket != ticket:
                return
            probe.done = True
            self._active_probe = None
            timer_to_remove = probe.timer_id
            probe.timer_id = None
            engine = probe.engine
            same_target = (engine is self.active and engine.context == probe.context
                           and engine.probe_ticket == ticket)
            if same_target:
                engine.probing = False
                engine.probe_seen = bool(seen)
                engine.probe_ticket = None
                engine.reachable = bool(seen)
            elif engine.probe_ticket == ticket:
                engine.probing = False
                engine.probe_ticket = None
            dispatch = probe.dispatch
        if not from_timeout and timer_to_remove is not None and self._source_remove is not None:
            try:
                self._source_remove(timer_to_remove)
            except Exception:
                pass
        if dispatch is not None:
            dispatch()
        self._start_next()

    def _start_next(self):
        while True:
            immediate_dispatch = None
            with self._lock:
                if self._active_probe is not None or not self._probe_queue:
                    return
                value, dispatch, cancelled = self._probe_queue.popleft()
                if cancelled():
                    continue
                engine = self.active
                if self._needs_probe(value, engine):
                    self._begin_probe_locked(engine, dispatch)
                    return
                immediate_dispatch = dispatch
            if immediate_dispatch is not None:
                immediate_dispatch()

    def submit_request(self, value, done, result, cancelled=None):
        is_cancelled = cancelled or done.is_set

        def dispatch():
            if is_cancelled():
                return False
            try:
                result.update(self.apply(value))
            except UnicodeError:
                result.update(error='Invalid input range')
            except ValueError as error:
                # All ValueErrors above contain fixed protocol messages.
                # Never include an exception that can contain input text.
                result.update(error=str(error))
            finally:
                done.set()
            return False

        def run_on_loop():
            if is_cancelled():
                return False
            mode = value.get('mode')
            probe_mode = mode in ('status', 'begin', 'phone-status', 'phone-text', 'phone-char')
            with self._lock:
                if probe_mode and self._active_probe is not None:
                    self._probe_queue.append((value, dispatch, is_cancelled))
                    return False
                engine = self.active
                if self._needs_probe(value, engine):
                    self._begin_probe_locked(engine, dispatch)
                    return False
            dispatch()
            return False

        self._schedule_idle(run_on_loop)

    def expire(self):
        for engine in self.engines:
            if engine.session and time.monotonic() - engine.updated > 10:
                engine.clear()
        return True


class Handler(socketserver.StreamRequestHandler):
    def handle(self):
        self.connection.settimeout(3)
        try:
            line = self.rfile.readline(limit + 1)
            if len(line) > limit or not line.endswith(b'\n'):
                raise ValueError('Invalid input request')
            value = json.loads(line)
            if not isinstance(value, dict):
                raise ValueError('Invalid input request')
            done = threading.Event()
            timed_out = threading.Event()
            result = {}
            self.server.bridge.submit_request(value, done, result, cancelled=timed_out.is_set)
            if not done.wait(2):
                timed_out.set()
                result = {'error': 'Input bridge timed out'}
            self.wfile.write((json.dumps(result, separators=(',', ':')) + '\n').encode())
        except (OSError, ValueError):
            pass


class Server(socketserver.ThreadingUnixStreamServer):
    daemon_threads = True

    def __init__(self, server_address, handler_class, bridge):
        self.bridge = bridge
        super().__init__(server_address, handler_class)


def main():
    import gi
    gi.require_version('IBus', '1.0')
    from gi.repository import IBus, GLib

    IBus.init()
    bridge = Bridge(
        probe_ready=prepare_probe(),
        release_mask=int(IBus.ModifierType.RELEASE_MASK),
        schedule_idle=GLib.idle_add,
        timeout_add=GLib.timeout_add,
        source_remove=GLib.source_remove,
        spawn_probe=default_spawn_probe,
        make_text=IBus.Text.new_from_string,
        attr_underline=IBus.AttrType.UNDERLINE,
        attr_underline_single=IBus.AttrUnderline.SINGLE,
        attr_background=IBus.AttrType.BACKGROUND,
        attr_foreground=IBus.AttrType.FOREGROUND,
        preedit_clear=IBus.PreeditFocusMode.CLEAR,
    )

    class Engine(IBus.Engine):
        __gtype_name__ = 'CageInputEngine'

        def __init__(self, **args):
            super().__init__(**args)
            init_engine_state(self)

        def clear(self):
            self.update_preedit_text(IBus.Text.new_from_string(''), 0, False)
            self.session = ''
            self.sequence = -1

        def do_focus_in(self):
            bridge.on_focus_in(self)

        def do_focus_in_id(self, path, client):
            bridge.on_focus_in_id(self, path, client)

        def do_focus_out(self):
            bridge.on_focus_out(self)

        def do_focus_out_id(self, path):
            self.do_focus_out()

        def do_reset(self):
            bridge.on_reset(self)

        def do_set_cursor_location(self, x, y, width, height):
            self.rect = [x, y, width, height]

        def do_set_content_type(self, purpose, hints):
            self.purpose = int(purpose)

        def do_process_key_event(self, keyval, keycode, state):
            return bridge.on_key_event(self, keyval, keycode, state)

    bus = IBus.Bus()
    if not bus.is_connected():
        raise RuntimeError('Private input bus unavailable')

    class Factory(IBus.Factory):
        def do_create_engine(self, name):
            options = dict(connection=bus.get_connection(),
                           object_path='/org/freedesktop/IBus/Cage/' + str(len(bridge.engines)))
            # Older IBus releases use the original per-context focus signals.
            # Newer IBus can reuse engines and supplies the explicit focus ID.
            if IBus.Engine.find_property('has-focus-id') is not None:
                options['has_focus_id'] = True
            engine = Engine(**options)
            bridge.engines.append(engine)
            return engine

    factory = Factory(connection=bus.get_connection(), object_path=IBus.PATH_FACTORY)
    component = IBus.Component(name='org.freedesktop.IBus.Cage', description='Cage host input',
                               version='1', license='MIT', author='Cage', homepage='',
                               command_line='', textdomain='')
    component.add_engine(IBus.EngineDesc(name='cage-host', longname='Cage Host Input',
                                       description='Host input transport', language='en',
                                       license='MIT', author='Cage', icon='', layout='us'))
    if not bus.register_component(component):
        raise RuntimeError('Private input engine unavailable')

    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    os.chmod(directory, 0o700)
    socket_path.unlink(missing_ok=True)
    server = Server(str(socket_path), Handler, bridge)
    os.chmod(socket_path, 0o600)
    threading.Thread(target=server.serve_forever, daemon=True).start()

    def activate():
        def finish(source, result):
            if source.set_global_engine_async_finish(result):
                (directory / 'ready').touch(mode=0o600)
        bus.set_global_engine_async('cage-host', 10000, None, finish)
        return False

    GLib.timeout_add(200, activate)
    GLib.timeout_add_seconds(1, bridge.expire)
    GLib.MainLoop().run()


if __name__ == '__main__':
    main()
