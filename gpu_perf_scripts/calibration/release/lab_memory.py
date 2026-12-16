"""One delegated systemd scope, with separate controller and job subtrees."""
import os
from pathlib import Path
import sys

GIB = 1 << 30


def configure(high, maximum, swap):
    """Run once before creating any threads, in an otherwise empty delegated scope."""
    if not (0 < high <= maximum and swap >= 0):
        raise ValueError("Require 0 < memory-high <= memory-max and nonnegative swap")
    current = Path("/proc/self/cgroup").read_text().strip()
    if not current.startswith("0::/") or not current.endswith("/mgpusim-lab.scope"):
        raise RuntimeError("Start in mgpusim-lab.scope with Delegate=yes (see release README)")
    root = Path("/sys/fs/cgroup") / current[4:]
    if "memory" not in (root/"cgroup.controllers").read_text().split():
        raise RuntimeError("This scope lacks the cgroup v2 memory controller")
    manager = root/"manager"
    manager.mkdir()
    (manager/"cgroup.procs").write_text("0")
    (root/"cgroup.subtree_control").write_text("+memory")
    jobs = root/"jobs"
    jobs.mkdir()
    for field, gib in (("high", high), ("max", maximum), ("swap.max", swap)):
        path = jobs/f"memory.{field}"
        path.write_text(str(gib * GIB))
        if int(path.read_text()) != gib * GIB:
            raise RuntimeError(f"Failed to set {path}")
    (jobs/"cgroup.subtree_control").write_text("+memory")
    return jobs


def prefix(slot):
    return [sys.executable, str(Path(__file__).resolve()), str(slot)] if slot else []


def oom_count(slot):
    if not slot:
        return 0
    events = (slot/"memory.events").read_text().splitlines()
    return int(dict(line.split() for line in events)["oom_kill"])


if __name__ == "__main__":
    # Join before exec so subprocess timeouts still target the simulator PID.
    (Path(sys.argv[1])/"cgroup.procs").write_text("0")
    os.execvp(sys.argv[2], sys.argv[2:])
