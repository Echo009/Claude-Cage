"""Offline fixtures for the VZ measurement script, including pre-mode builds."""
from contextlib import redirect_stdout
import importlib.util
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("measure", Path(__file__).with_name("measure-vz-memory.py"))
measure = importlib.util.module_from_spec(spec)
spec.loader.exec_module(measure)
MIB = 1 << 20


class Measurement(unittest.TestCase):
    def setUp(self):
        self.obs = {
            "pid": 99, "cpus": 4, "maximum_bytes": 4096 * MIB, "target_bytes": 3072 * MIB,
            "updated_at": "t1", "observed_at": "t1", "host_pressure": False, "pressure": False,
            "guest": {"boot_id": "private-id", "balloon_bytes": 0, "available_bytes": 2048 * MIB,
                      "oom_kills": 3, "memory_stall_percent": 0.5, "io_stall_percent": 1.2},
        }
        self.process = "2097152 Tue Dec 15 12:34:56 2026"
        self.reads = patch.object(measure, "read", side_effect=self.read)
        self.reads.start()
        self.addCleanup(self.reads.stop)

    def read(self, *args):
        if args[0] == "/bin/ps":
            self.assertEqual(args, ("/bin/ps", "-p", "123", "-o", "rss=", "-o", "lstart="))
            return self.process
        if args[0] == "/usr/sbin/sysctl":
            if args[-1] == "vm.swapusage":
                return "total = 2048.00M  used = 123.25M  free = 1924.75M (encrypted)"
            self.assertEqual(args[-1], "kern.memorystatus_vm_pressure_level")
            return "2"
        self.assertEqual(args, ("cage", "agent", "call", "resources.get"))
        return json.dumps({"data": {"running": True, "observation": self.obs}})

    def test_legacy_ack_uses_previous_target_only_on_new_probes(self):
        sampler = measure.Sampler("73dcdd59", 123)
        self.obs["host_memory_warning"] = True
        self.assertIsNone(sampler.sample(0)["previous_target_reflected"])
        self.assertIsNone(sampler.sample(2)["previous_target_reflected"])
        del self.obs["host_memory_warning"]
        self.obs.update(updated_at="t2", observed_at="t2", target_bytes=2048 * MIB)
        self.obs["guest"]["balloon_bytes"] = 1024 * MIB
        row = sampler.sample(4)
        self.assertIs(row["host_warning"], False)
        self.assertTrue(row["previous_target_reflected"])
        self.assertEqual((row["target_mib"], row["guest_balloon_mib"]), (2048, 1024))
        self.assertNotIn("acknowledged_mib", row)

    def test_smart_restoration_and_stale_guest(self):
        self.obs["memory_reclaim"] = dict(mode="smart", active=True, requested_bytes=1024 * MIB)
        sampler = measure.Sampler("smart", 123)
        start = sampler.sample(0)
        self.obs.update(updated_at="t2", target_bytes=4096 * MIB, error="private-error")
        self.obs["memory_reclaim"].update(active=False, result="probe_failed", request="private-id")
        end = sampler.sample(2)
        self.assertIsNone(end["guest_available_mib"])
        self.assertIsNone(end["previous_target_reflected"])
        self.assertEqual(end["result"], "probe_failed")
        self.assertNotIn("private", json.dumps(end))
        report = measure.summarize([start, end])
        self.assertEqual(report["probe_errors"], 1)
        self.assertIsNone(report["oom_kills_delta"])

    def test_process_replacement_or_wrong_mode_stops_collection(self):
        sampler = measure.Sampler("standard", 123)
        self.assertIsNone(sampler.sample(0)["host_warning"])
        self.process = "1048576 Tue Dec 15 12:35:10 2026"
        with self.assertRaises(SystemExit):
            sampler.sample(2)
        with self.assertRaises(SystemExit):
            measure.Sampler("manual", 123).sample(0)

    def test_offline_comparison_checks_budget_and_aligns_on_warning_end(self):
        sampler = measure.Sampler("standard", 123)
        first = sampler.sample(0)
        second = dict(first, elapsed_s=2, mac_level=1)
        third = dict(second, elapsed_s=32, vm_rss_mib=first["vm_rss_mib"]-5)
        output = io.StringIO()
        with tempfile.TemporaryDirectory() as tmp:
            paths = [Path(tmp) / name for name in ("baseline", "candidate")]
            for path, name, duration in zip(paths, ("standard", "smart"), (20, 21)):
                rows = [dict(row, case=name) for row in (first, second, third)]
                rows.append(dict(summary=name, samples=3, task_exit=0, task_s=duration))
                path.write_text("".join(json.dumps(row)+"\n" for row in rows), encoding="utf-8")
            with redirect_stdout(output):
                self.assertEqual(measure.main(["--compare", *map(str, paths)]), 0)
            result = json.loads(output.getvalue().splitlines()[-1])
            self.assertEqual(result["vm_rss_mib_vs_warning_30s"], -5)
            self.assertNotIn("vm_rss_mib_vs_warning_600s", result)
            self.assertEqual(result["task_change_pct"], 5)
            rows[0]["cpus"] += 1
            paths[1].write_text("".join(json.dumps(row)+"\n" for row in rows), encoding="utf-8")
            with self.assertRaises(SystemExit):
                measure.compare(paths)

    def test_timed_task_and_summary_do_not_log_command_or_output(self):
        self.obs["memory_reclaim"] = dict(mode="manual", active=True, acknowledged_bytes=512 * MIB)
        stream = io.StringIO()
        with patch.object(sys, "platform", "darwin"), redirect_stdout(stream):
            code = measure.main(["--case", "manual", "--vm-pid", "123", "--seconds", "1",
                                 "--", sys.executable, "-c", "print('private-command'); exit(7)"])
        self.assertEqual(code, 7)
        self.assertNotIn("private", stream.getvalue())
        *rows, summary = map(json.loads, stream.getvalue().splitlines())
        self.assertEqual(rows[0]["acknowledged_mib"], 512)
        self.assertEqual((summary["vm_rss_mib_peak"], summary["mac_swap_mib_start"]), (2048, 123.25))
        self.assertEqual(summary["oom_kills_delta"], 0)
        self.assertEqual(summary["task_exit"], 7)
        self.assertGreaterEqual(summary["task_s"], 0)


if __name__ == "__main__":
    unittest.main()
