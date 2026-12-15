#!/usr/bin/env python3
"""Compare running macOS VZ guests under the same Desktop and build workload.

    python3 scripts/measure-vz-memory.py --case smart --vm-pid 123 --seconds 600 > smart.jsonl
    python3 scripts/measure-vz-memory.py --compare standard.jsonl old.jsonl smart.jsonl

Use the VM service PID from Activity Monitor, not the Cage hostagent PID.
Repeat with standard, 73dcdd59, smart and manual. Select the build and mode
yourself. In manual mode click release at the same elapsed time each run.
Optionally append -- followed by the workload executable and arguments before
the redirection. Its output is discarded. Sampling covers at least --seconds
and continues through task completion. The last JSON line is the summary.

Kernel pressure levels are 1 normal, 2 warning, 4 critical. Polling can miss
short events. RSS covers one process and macOS swap is system-wide. Neither
the target nor a guest balloon acknowledgement measures host savings.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import re
import subprocess
import sys
import time


def read(*args):
    return subprocess.check_output(args, text=True, stderr=subprocess.DEVNULL, timeout=6).strip()


def swap_mib(text):
    match = re.search(r"\bused\s*=\s*(\d+(?:\.\d+)?)\s*([KMGT])", text)
    if not match:
        raise ValueError("missing vm.swapusage")
    return round(float(match[1]) * 1024 ** ("KMGT".index(match[2]) - 1), 3)


def mib(value):
    return round(value / (1 << 20), 3) if type(value) is int else None


class Sampler:
    def __init__(self, case, pid):
        self.case, self.pid = case, pid
        self.identity = self.updated = self.target = None

    def sample(self, elapsed):
        rss, start = read("/bin/ps", "-p", str(self.pid), "-o", "rss=", "-o", "lstart=").split(maxsplit=1)
        swap = swap_mib(read("/usr/sbin/sysctl", "-n", "vm.swapusage"))
        level = int(read("/usr/sbin/sysctl", "-n", "kern.memorystatus_vm_pressure_level"))
        data = json.loads(read("cage", "agent", "call", "resources.get"))["data"]
        obs = data["observation"]
        if not data["running"] or data.get("runtime") == "container" or not obs:
            sys.exit("A running local VM with a current resource observation is required.")
        reclaim = obs.get("memory_reclaim", {})
        mode = reclaim.get("mode")
        if mode != self.case and not (mode is None and self.case in ("standard", "73dcdd59")):
            sys.exit("Reclaim mode does not match --case. Check the running build and mode.")

        guest = obs.get("guest", {})
        maximum, target = obs["maximum_bytes"], obs["target_bytes"]
        identity = start, obs["pid"], guest.get("boot_id"), maximum, obs["cpus"], mode
        if self.identity is not None and identity != self.identity:
            sys.exit("VM process, guest or configuration changed. Restart the measurement.")
        self.identity = identity

        # A failed probe retains the old guest. A successful probe observes
        # the balloon *before* the controller accepts this tick's next target.
        fresh = bool(guest) and obs["observed_at"] == obs["updated_at"]
        if elapsed == 0 and not fresh:
            sys.exit("Wait for a successful guest probe before measuring.")
        if not fresh:
            guest = {}
        duplicate = self.updated == obs["updated_at"]
        reflected = None
        if fresh and not duplicate and self.target is not None and self.target < maximum:
            reflected = guest["balloon_bytes"] >= maximum - self.target
        self.updated, self.target = obs["updated_at"], target

        # Whitelist fields. Do not emit IDs, raw errors, commands or responses.
        row = {
            "case": self.case, "elapsed_s": round(elapsed, 3), "cpus": obs["cpus"],
            "vm_rss_mib": round(int(rss) / 1024, 3), "mac_swap_mib": swap, "mac_level": level,
            "host_warning": obs.get("host_memory_warning", False if mode or self.case == "73dcdd59" else None),
            "host_critical": obs["host_pressure"], "probe_error": bool(obs.get("error")),
            "duplicate": duplicate, "maximum_mib": mib(maximum), "target_mib": mib(target),
            "previous_target_reflected": reflected, "guest_balloon_mib": mib(guest.get("balloon_bytes")),
            "guest_available_mib": mib(guest.get("available_bytes")),
            "guest_pressure": obs["pressure"] if fresh else None, "oom_kills": guest.get("oom_kills"),
            "memory_psi10_pct": guest.get("memory_stall_percent"),
            "memory_psi300_pct": guest.get("memory_stall_300_percent"),
            "io_psi10_pct": guest.get("io_stall_percent"), "io_psi300_pct": guest.get("io_stall_300_percent"),
        }
        if mode:
            row.update(mode=mode, active=reclaim["active"], result=reclaim.get("result"),
                       requested_mib=mib(reclaim.get("requested_bytes", 0)),
                       acknowledged_mib=mib(reclaim.get("acknowledged_bytes", 0)))
        return row


def summarize(rows):
    first, last = rows[0], rows[-1]
    report = {
        "summary": first["case"], "duration_s": last["elapsed_s"], "samples": len(rows),
        "mac_warning_or_higher_samples": sum(r["mac_level"] >= 2 for r in rows),
        "guest_pressure_samples": sum(r["guest_pressure"] is True for r in rows),
        "probe_errors": sum(r["probe_error"] for r in rows),
        "oom_kills_delta": last["oom_kills"] - first["oom_kills"] if last["oom_kills"] is not None else None,
    }
    for name in ("vm_rss_mib", "mac_swap_mib"):
        report[name + "_start"] = first[name]
        report[name + "_end"] = last[name]
        report[name + "_peak"] = max(r[name] for r in rows)
    for name, fn in (("guest_available_mib", min), ("target_mib", min),
                     ("guest_balloon_mib", max), ("memory_psi10_pct", max)):
        report[name + "_" + fn.__name__] = fn(r[name] for r in rows if r[name] is not None)
    # Align the runs on the first observed warning -> normal transition.
    # Do not silently substitute end-of-run values for missing follow-up.
    for before, after in zip(rows, rows[1:]):
        if before["mac_level"] >= 2 and after["mac_level"] == 1:
            report["warning_cleared_s"] = after["elapsed_s"]
            for delay in (0, 30, 600):
                at = after["elapsed_s"] + delay
                observed = next((r for r in rows if at <= r["elapsed_s"] < at + 5), None)
                if observed:
                    for name in ("vm_rss_mib", "mac_swap_mib"):
                        report[f"{name}_vs_warning_{delay}s"] = round(observed[name] - before[name], 3)
            break
    return report


def compare(paths):
    """Compare complete measurements offline without running a workload."""
    baseline = None
    results = []
    for path in paths:
        with Path(path).open(encoding="utf-8") as source:
            rows = [json.loads(line) for line in source if line.strip()]
        if len(rows) < 3 or "summary" not in rows[-1]:
            sys.exit("Missing samples or summary. Use complete JSONL measurements.")
        saved = rows.pop()
        first = rows[0]
        if saved["samples"] != len(rows) or saved["summary"] != first["case"]:
            sys.exit("Incomplete or mixed measurements.")
        if baseline is None:
            baseline = first
        if any((r["maximum_mib"], r["cpus"]) != (baseline["maximum_mib"], baseline["cpus"])
               or r["case"] != first["case"] for r in rows):
            sys.exit("The guest budget, CPU count or case changed.")
        result = summarize(rows)
        if "task_exit" in saved:
            result.update(task_exit=saved["task_exit"], task_s=saved["task_s"])
        if results and result.get("task_exit") == results[0].get("task_exit") == 0 and results[0]["task_s"] > 0:
            result["task_change_pct"] = round(100 * (result["task_s"] / results[0]["task_s"] - 1), 2)
        results.append(result)
    for result in results:
        print(json.dumps(result))
    return 0


def timed_task(command):
    start = time.monotonic()
    result = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    return {"task_s": round(time.monotonic() - start, 3), "task_exit": result.returncode}


def measure(sampler, seconds, command):
    rows = [sampler.sample(0)]
    print(json.dumps(rows[0]), flush=True)
    with ThreadPoolExecutor(max_workers=1) as pool:
        start = time.monotonic()
        task = pool.submit(timed_task, command) if command else None
        elapsed = 0
        while elapsed < seconds or (task and not task.done()):
            due = min(elapsed + 2, seconds) if elapsed < seconds else elapsed + 2
            time.sleep(max(0, start + due - time.monotonic()))
            elapsed = time.monotonic() - start
            rows.append(sampler.sample(elapsed))
            print(json.dumps(rows[-1]), flush=True)
            if task and task.done() and task.exception():
                task.result()
        report = summarize(rows)
        if task:
            report.update(task.result())
        print(json.dumps(report))
        return report.get("task_exit", 0)


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    if argv[:1] == ["--compare"]:
        if len(argv) < 3:
            parser.error("Specify the baseline and at least one other JSONL measurement.")
        return compare(argv[1:])
    parser.add_argument("--case", required=True, choices=("standard", "73dcdd59", "smart", "manual"))
    parser.add_argument("--vm-pid", type=int, required=True)
    parser.add_argument("--seconds", type=int, default=600)
    split = argv.index("--") if "--" in argv else len(argv)
    args = parser.parse_args(argv[:split])
    if sys.platform != "darwin" or args.vm_pid <= 0 or args.seconds <= 0:
        parser.error("Run on macOS with a positive VM PID and sampling duration.")
    if split == len(argv) - 1:
        parser.error("Expected an executable after --.")
    return measure(Sampler(args.case, args.vm_pid), args.seconds, argv[split + 1:])


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv[1:]))
    except (OSError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
        sys.exit("Measurement failed. Check the VM PID, macOS counters, cage agent and workload executable.")
