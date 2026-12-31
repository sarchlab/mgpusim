"""Compile the checked-in reference into ordered, comparable queue entries."""
import hashlib
import json

import wave_reference
from workflow import matrix_rows

# Every series declares its scaling axis. Only these additional dimensions
# can vary across series. In particular, stride, layout, instruction, cache
# policy, precision and thread count are never ordered by magnitude.
MORE_AXES = {
    "instruction_cost": ("ops_per_iter", "num_blocks"),
    "loop_wait": ("ops_per_iter", "num_blocks"),
    "instruction_sequence": ("num_blocks",),
    "code_fetch_latency": ("loops", "num_blocks"),
    "fp16_throughput": ("num_blocks",),
    "fp32_throughput": ("num_blocks",),
    "fp64_throughput": ("num_blocks",),
    "int32_throughput": ("num_blocks",),
    "atomic_operations": ("num_blocks",),
}


def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True).encode()).hexdigest()


def coordinates(i, series, case):
    benchmark = series["benchmark"]
    fixed = {**series["parameters"], **case.get("parameters", {})}
    values = [case["x"]]
    for axis in MORE_AXES.get(benchmark, ()):
        values.append(fixed.pop(axis))
    if any(type(n) is not int or n < 0 for n in values):
        raise ValueError(f"Invalid scaling coordinates {values}")
    # GPU, simulator revision and mode are fixed by the run. Default to no
    # cross-series comparison even for otherwise identical parameter maps.
    scope = None if benchmark in MORE_AXES else i
    # K increases outstanding stores while reducing the number of waits.
    # A timeout at small K therefore cannot prune a larger burst.
    if benchmark == "store_ack_latency":
        fixed["burst"] = case["x"]
    # A larger shift moves the same instructions, without increasing the work.
    if benchmark == "instruction_fetch_layout":
        fixed["shift_bytes"] = case["x"]
    family = digest([scope, benchmark, series["sample"], series["kind"], series["axis"], fixed])
    return family, values


def tasks(selected):
    # Breadth 0 picks a minimum per benchmark, 1 covers remaining series,
    # then increasing depth. Successors become eligible independently.
    minimum = {}
    for i, series in selected.items():
        name = series["benchmark"]
        candidate = min(case["x"] for case in series["cases"]), i
        minimum[name] = min(minimum.get(name, candidate), candidate)
    for i, series in selected.items():
        bench = series["benchmark"]
        ordered = sorted(enumerate(series["cases"]), key=lambda item: item[1]["x"])
        for pos, (index, case) in enumerate(ordered):
            family, axes = coordinates(i, series, case)
            identity = [bench, series["sample"], case["args"], case["x"]]
            if "wave_clock" in case:
                identity.extend((case["wave_clock"], case["launches"]))
                if "manifest" in case["wave_clock"]:
                    identity.append(wave_reference.digest())
            fingerprint = digest(identity)
            breadth = 0 if pos == 0 and i == minimum[bench][1] else pos + 1
            yield i, pos, index, fingerprint, family, axes, breadth


def select(reference, benchmark):
    return {row["id"]: reference["series"][row["id"]]
            for row in matrix_rows(reference, benchmark)}
