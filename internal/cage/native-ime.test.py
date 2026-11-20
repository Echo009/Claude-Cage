import heapq
import importlib.util
import json
from pathlib import Path
import socket
import tempfile
import threading
import time
import unittest


spec = importlib.util.spec_from_file_location('native_ime', Path(__file__).with_name('native-ime.py'))
native_ime = importlib.util.module_from_spec(spec)
spec.loader.exec_module(native_ime)


class FakeText:
    def __init__(self, text):
        self.text = text
        self.attributes = []

    def append_attribute(self, kind, value, start, end):
        self.attributes.append((kind, value, start, end))


class FakeEngine:
    def __init__(self):
        native_ime.init_engine_state(self)
        self.preedit = ''
        self.committed = []

    def clear(self):
        self.preedit = ''
        self.session = ''
        self.sequence = -1

    def update_preedit_text(self, text, cursor, visible):
        self.preedit = text.text if visible else ''

    def update_preedit_text_with_mode(self, text, cursor, visible, mode):
        self.preedit = text.text if visible else ''

    def commit_text(self, text):
        self.committed.append(text.text)


class FakeMainLoop:
    """Minimal single-threaded GLib-like main loop supporting idle_add, timeout_add, source_remove."""

    def __init__(self):
        self._cond = threading.Condition()
        self._heap = []
        self._next_id = 0
        self._cancelled = set()
        self._stopped = False
        self._thread = threading.Thread(target=self._run, daemon=True)
        self._thread.start()

    def _schedule(self, delay_s, fn):
        with self._cond:
            self._next_id += 1
            source_id = self._next_id
            heapq.heappush(self._heap, (time.monotonic() + delay_s, source_id, fn))
            self._cond.notify()
            return source_id

    def idle_add(self, fn):
        return self._schedule(0.0, fn)

    def timeout_add(self, delay_ms, fn):
        return self._schedule(delay_ms / 1000.0, fn)

    def source_remove(self, source_id):
        with self._cond:
            self._cancelled.add(source_id)
            return True

    def call_sync(self, fn):
        done = threading.Event()
        holder = []

        def wrapped():
            try:
                holder.append((fn(), None))
            except BaseException as exc:
                holder.append((None, exc))
            finally:
                done.set()
            return False

        self.idle_add(wrapped)
        done.wait(2)
        value, exc = holder[0]
        if exc is not None:
            raise exc
        return value

    def _run(self):
        while True:
            with self._cond:
                while not self._stopped and not self._heap:
                    self._cond.wait()
                if self._stopped:
                    return
                due, source_id, fn = self._heap[0]
                now = time.monotonic()
                if due > now:
                    self._cond.wait(due - now)
                    continue
                heapq.heappop(self._heap)
                if source_id in self._cancelled:
                    self._cancelled.discard(source_id)
                    continue
            fn()

    def stop(self):
        with self._cond:
            self._stopped = True
            self._cond.notify_all()
        self._thread.join(timeout=2)


class ProbeServerHarness:
    def __init__(self, *, spawn_probe, probe_timeout_ms=300):
        self.loop = FakeMainLoop()
        self.bridge = native_ime.Bridge(
            probe_ready=True,
            probe_timeout_ms=probe_timeout_ms,
            schedule_idle=self.loop.idle_add,
            timeout_add=self.loop.timeout_add,
            source_remove=self.loop.source_remove,
            spawn_probe=spawn_probe,
            make_text=FakeText,
        )
        self.engine = FakeEngine()
        self.bridge.engines.append(self.engine)
        self.tmpdir = tempfile.TemporaryDirectory()
        self.sock_path = Path(self.tmpdir.name) / 'input.sock'
        self.server = native_ime.Server(str(self.sock_path), native_ime.Handler, self.bridge)
        self.server_thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        self.server_thread.start()

    def request(self, payload):
        with socket.socket(socket.AF_UNIX) as client:
            client.settimeout(3)
            client.connect(str(self.sock_path))
            client.sendall((json.dumps(payload, separators=(',', ':')) + '\n').encode())
            line = client.makefile('rb').readline(native_ime.limit + 1)
        return json.loads(line.decode())

    def close(self):
        self.server.shutdown()
        self.server.server_close()
        self.loop.stop()
        self.tmpdir.cleanup()


class NativeIMEProbeTests(unittest.TestCase):
    def test_delayed_f24_response_succeeds_beyond_old_45ms_limit(self):
        harness = None

        def spawn_delayed():
            # Simulates a loaded guest where xdotool -> X11 -> Chromium -> IBus takes 90ms.
            harness.loop.timeout_add(90, lambda: (harness.bridge.on_key_event(harness.engine, native_ime.probe_key), False)[1])

        harness = ProbeServerHarness(spawn_probe=spawn_delayed, probe_timeout_ms=300)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: (harness.bridge.on_focus_in(harness.engine), setattr(harness.engine, 'rect', [10, 20, 1, 24])))

        started = time.monotonic()
        reply = harness.request({'mode': 'status'})
        elapsed_ms = (time.monotonic() - started) * 1000

        self.assertTrue(reply['available'], f'delayed 90ms probe falsely failed: {reply}')
        self.assertEqual(reply['context'], harness.engine.context)
        self.assertEqual(reply['rect'], [10, 20, 1, 24])
        # Should wake immediately upon F24 receipt instead of waiting the full 300ms timeout.
        self.assertLess(elapsed_ms, 260)

    def test_overlapping_status_and_begin_probes_serialize_without_race(self):
        harness = None
        in_flight = 0
        max_concurrent = 0
        spawn_count = 0
        probe_lock = threading.Lock()

        def spawn_serialized():
            nonlocal in_flight, max_concurrent, spawn_count
            with probe_lock:
                in_flight += 1
                spawn_count += 1
                max_concurrent = max(max_concurrent, in_flight)

            def deliver():
                nonlocal in_flight
                with probe_lock:
                    in_flight -= 1
                consumed = harness.bridge.on_key_event(harness.engine, native_ime.probe_key)
                self.assertTrue(consumed)
                return False

            harness.loop.timeout_add(50, deliver)

        harness = ProbeServerHarness(spawn_probe=spawn_serialized, probe_timeout_ms=300)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in(harness.engine))
        context = harness.engine.context
        session = 'a' * 32

        results = {}
        barrier = threading.Barrier(3)

        def call(name, payload):
            barrier.wait()
            results[name] = harness.request(payload)

        threads = [
            threading.Thread(target=call, args=('status1', {'mode': 'status'})),
            threading.Thread(target=call, args=('begin', {'mode': 'begin', 'session': session, 'sequence': 0, 'context': context})),
            threading.Thread(target=call, args=('status2', {'mode': 'status', 'session': session})),
        ]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join(timeout=3)

        self.assertEqual(max_concurrent, 1, 'overlapping probes ran concurrently instead of serializing')
        self.assertEqual(spawn_count, 3)
        for name in ('status1', 'begin', 'status2'):
            self.assertTrue(results[name].get('available'), f'{name} failed under concurrency: {results[name]}')
            self.assertEqual(results[name].get('context'), context)

    def test_unresponsive_probe_times_out_cleanly(self):
        harness = ProbeServerHarness(spawn_probe=lambda: None, probe_timeout_ms=100)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in(harness.engine))

        started = time.monotonic()
        reply = harness.request({'mode': 'status'})
        elapsed_ms = (time.monotonic() - started) * 1000

        self.assertEqual(reply, {'available': False})
        self.assertGreaterEqual(elapsed_ms, 85)
        self.assertFalse(harness.engine.reachable)
        self.assertFalse(harness.engine.probing)

    def test_context_switch_during_probe_prevents_stale_callback_from_clobbering_new_target(self):
        harness = None
        deliver_late = []

        def spawn_controlled():
            # Record a callback that will fire AFTER focus switches to a new context.
            deliver_late.append(lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key))

        harness = ProbeServerHarness(spawn_probe=spawn_controlled, probe_timeout_ms=250)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in_id(harness.engine, '/field/1', 'chromium'))
        old_context = harness.engine.context

        reply_holder = {}
        req_thread = threading.Thread(
            target=lambda: reply_holder.update(harness.request({
                'mode': 'begin', 'session': 'b' * 32, 'sequence': 0, 'context': old_context,
            }))
        )
        req_thread.start()

        # Wait until the probe has been spawned for /field/1.
        deadline = time.monotonic() + 1.0
        while not deliver_late and time.monotonic() < deadline:
            time.sleep(0.005)
        self.assertEqual(len(deliver_late), 1)

        # Switch to a different input field before F24 arrives.
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in_id(harness.engine, '/field/2', 'chromium'))
        new_context = harness.engine.context
        self.assertNotEqual(old_context, new_context)

        # Deliver the late F24 key event from the old probe: it must NOT mark the new context reachable.
        consumed = harness.loop.call_sync(deliver_late[0])
        self.assertFalse(consumed)
        self.assertFalse(harness.engine.reachable)

        req_thread.join(timeout=2)
        self.assertEqual(reply_holder, {'available': False})

    def test_spawn_oserror_does_not_hang_request(self):
        def broken_spawn():
            raise OSError('xdotool missing')

        harness = ProbeServerHarness(spawn_probe=broken_spawn, probe_timeout_ms=300)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in(harness.engine))

        started = time.monotonic()
        reply = harness.request({'mode': 'status'})
        elapsed_ms = (time.monotonic() - started) * 1000

        self.assertEqual(reply, {'available': False})
        self.assertLess(elapsed_ms, 200)

    def test_trailing_key_release_does_not_complete_queued_probe_and_is_consumed(self):
        harness = None
        spawns = []
        second_spawned = threading.Event()

        def spawn_probe():
            spawns.append(len(spawns) + 1)
            if len(spawns) == 2:
                second_spawned.set()

        harness = ProbeServerHarness(spawn_probe=spawn_probe, probe_timeout_ms=250)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in(harness.engine))
        context = harness.engine.context

        results = {}
        first_done = threading.Event()
        second_done = threading.Event()

        def call_first():
            results['first'] = harness.request({'mode': 'status'})
            first_done.set()

        def call_second():
            results['second'] = harness.request({
                'mode': 'begin', 'session': 'c' * 32, 'sequence': 0, 'context': context,
            })
            second_done.set()

        t1 = threading.Thread(target=call_first)
        t1.start()
        deadline = time.monotonic() + 1.0
        while len(spawns) < 1 and time.monotonic() < deadline:
            time.sleep(0.005)
        self.assertEqual(len(spawns), 1)

        # Queue Probe #2 while Probe #1 is still in-flight.
        t2 = threading.Thread(target=call_second)
        t2.start()
        deadline = time.monotonic() + 1.0
        while not harness.loop.call_sync(lambda: len(harness.bridge._probe_queue)) and time.monotonic() < deadline:
            time.sleep(0.005)

        # Probe #1 receives KeyPress(F24) -> completes Probe #1 and starts Probe #2.
        consumed_press_1 = harness.loop.call_sync(
            lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, 0)
        )
        self.assertTrue(consumed_press_1)
        self.assertTrue(first_done.wait(1.0))
        self.assertTrue(results['first'].get('available'))
        self.assertTrue(second_spawned.wait(1.0))
        self.assertEqual(len(spawns), 2)

        # Probe #1's trailing KeyRelease(F24) arrives while Probe #2 is in-flight:
        # it must be consumed cleanly AND must NOT complete Probe #2.
        consumed_release_1 = harness.loop.call_sync(
            lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, native_ime.RELEASE_MASK)
        )
        self.assertTrue(consumed_release_1)
        self.assertFalse(second_done.is_set(), 'trailing KeyRelease(F24) falsely completed Probe #2')
        self.assertTrue(harness.loop.call_sync(lambda: harness.engine.probing))

        # Now Probe #2's own KeyPress(F24) arrives -> consumed and completes Probe #2.
        consumed_press_2 = harness.loop.call_sync(
            lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, 0)
        )
        self.assertTrue(consumed_press_2)
        self.assertTrue(second_done.wait(1.0))
        self.assertTrue(results['second'].get('available'))

        # Probe #2's trailing KeyRelease(F24) is also consumed cleanly (no leak to Chromium).
        consumed_release_2 = harness.loop.call_sync(
            lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, native_ime.RELEASE_MASK)
        )
        self.assertTrue(consumed_release_2)
        t1.join(timeout=2)
        t2.join(timeout=2)

    def test_trailing_key_release_alone_still_lets_unresponsive_second_probe_time_out(self):
        harness = None
        spawns = []
        second_spawned = threading.Event()

        def spawn_probe():
            spawns.append(len(spawns) + 1)
            if len(spawns) == 2:
                second_spawned.set()

        harness = ProbeServerHarness(spawn_probe=spawn_probe, probe_timeout_ms=100)
        self.addCleanup(harness.close)
        harness.loop.call_sync(lambda: harness.bridge.on_focus_in(harness.engine))

        results = {}
        t1 = threading.Thread(target=lambda: results.__setitem__('first', harness.request({'mode': 'status'})))
        t1.start()
        deadline = time.monotonic() + 1.0
        while len(spawns) < 1 and time.monotonic() < deadline:
            time.sleep(0.005)
        t2 = threading.Thread(target=lambda: results.__setitem__('second', harness.request({'mode': 'status'})))
        t2.start()
        while not harness.loop.call_sync(lambda: len(harness.bridge._probe_queue)) and time.monotonic() < deadline:
            time.sleep(0.005)

        # Complete Probe #1 with KeyPress(F24), then send ONLY Probe #1's trailing KeyRelease(F24).
        harness.loop.call_sync(lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, 0))
        self.assertTrue(second_spawned.wait(1.0))
        consumed_release = harness.loop.call_sync(
            lambda: harness.bridge.on_key_event(harness.engine, native_ime.probe_key, 0, native_ime.RELEASE_MASK)
        )
        self.assertTrue(consumed_release)

        t1.join(timeout=2)
        t2.join(timeout=2)
        self.assertTrue(results['first'].get('available'))
        self.assertEqual(results['second'], {'available': False})

    def test_utf16_index_handles_bmp_and_surrogates(self):
        self.assertEqual(native_ime.utf16_index('你好🙂a', 0), 0)
        self.assertEqual(native_ime.utf16_index('你好🙂a', 2), 2)
        self.assertEqual(native_ime.utf16_index('你好🙂a', 4), 3)
        self.assertEqual(native_ime.utf16_index('你好🙂a', 5), 4)
        with self.assertRaises(ValueError):
            native_ime.utf16_index('🙂', 1)
        with self.assertRaises(ValueError):
            native_ime.utf16_index('abc', -1)


if __name__ == '__main__':
    unittest.main()
