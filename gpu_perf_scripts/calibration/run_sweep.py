#!/usr/bin/env python3
"""Generic MI300X calibration sweep for ONE microbenchmark.

Reads the ground-truth CSV for <benchmark>, runs the matching mgpusim sample in
timing mode at each measured configuration, and writes a sim-results CSV that
plot_calibration.py consumes.

Each benchmark's SPEC maps the ground-truth params to the sample's CLI flags. A
sample may not expose every ground-truth param (e.g. fp64/int32 have no
threads_per_block flag); those params are simply not set, so configs that differ
only in an unsupported param produce identical sim runs -- memoized here, and the
sim curve repeats across that dimension in the report (the honest result).

Usage:  run_sweep.py <benchmark> <out.csv> [--ref CSV]
Env: PER_RUN_TIMEOUT (s, default 1800), SWEEP_TIMEOUT (s, default 86400).
"""
import argparse
import csv
import os
import subprocess
import sqlite3
import sys
import tempfile
import time

from release.benchmark_names import canonical_name
from calib_common import parse_ns, xparse

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(SCRIPT_DIR, "..", ".."))
COMMON = ["-timing", "-kernel-only-tracing", "-arch", "cdna3", "-gpu", "mi300x", "-disable-rtm"]

# benchmark -> {sample dir, scaling-value flag, ground-truth-param -> CLI flag}.
#
# Only benchmarks whose sim sample is a FAITHFUL port of the ground-truth kernel
# are listed (same benchmark package). Ground-truth benchmarks with no sim runner
# (atomic_operations, cache_bandwidth, empty_kernel, pcie_bandwidth,
# tensor_core_throughput, warp_shuffle, altis_gups/particlefilter, chai_*,
# graph_*, lonestar_*, npb_cg/is/mg, parboil_histogram/spmv) or only a
# different-kernel sample (cuda_* vs nbody/matrixtranspose, shoc_* vs the generic
# fft/stencil2d/spmv/sort samples, polybench_atax/bicg, rodinia_bfs/kmeans/nw) are
# intentionally omitted -- calibrating against a different kernel is meaningless.
# Most samples expose only their scaling dimension; unsupported ground-truth
# params (block_size, precision, ...) are simply not passed (the sim curve then
# repeats across that dimension -- the honest result).
#
# KERNEL-FIDELITY CAVEATS (from diffing MGPUSim native kernels vs current
# gpu_benchmarks .hip; the recent gpu_benchmarks updates are harness-only, so
# these are pre-existing port divergences, not staleness):
#  - heteromark_{aes,fir,pagerank}: GENUINE kernel drift -> DISABLED above.
#  - memory_bandwidth: ground truth is host hipMemcpy D2D (no kernel); the sim
#    proxies it with a copy kernel -- same D2D direction, different mechanism.
#  - fp64_throughput, polybench_gramschmidt, rodinia_hotspot3d, npb_ep,
#    parboil_cutcp: intentional, documented CDNA3/gfx942 emulator workarounds
#    (memory-sourced operands / serial-reduction-instead-of-atomics / z-loop /
#    per-thread-output / dropped-unused-param). Numerically equivalent, but the
#    timing profile of the adapted step is not a faithful match -- read with care.
#  - shared_mem_bandwidth: kernel logic matches but LDS footprint differs
#    (gpu_benchmarks 48 KB vs sim 2 KB) -> different occupancy; consider aligning.
SPECS = {
    # --- Tier-1 microbenchmarks ---
    "fp32_throughput":      {"sample": "fp32_throughput",      "scaling_flag": "-fmas",
                             "params": {"num_blocks": "-num-blocks", "threads_per_block": "-threads-per-block"}},
    "fp16_throughput":      {"sample": "fp16_throughput",      "scaling_flag": "-fmas-per-thread",
                             "params": {"num_blocks": "-num-blocks", "threads_per_block": "-threads-per-block"}},
    "fp64_throughput":      {"sample": "fp64_throughput",      "scaling_flag": "-fmas-per-thread",
                             "params": {"num_blocks": "-num-blocks", "threads_per_block": "-threads-per-block"}},
    "int32_throughput":     {"sample": "int32_throughput",     "scaling_flag": "-mads",
                             "params": {"num_blocks": "-blocks", "threads_per_block": "-threads-per-block"}},
    # -size is a float32 ELEMENT count; ground truth scales by buffer_size_mb, so
    # convert MiB -> float32 elements (1 MiB / 4 bytes).
    "memory_bandwidth":     {"sample": "memory_bandwidth",     "scaling_flag": "-size",
                             "params": {}, "scaling_xform": lambda v: int(v) * 1024 * 1024 // 4},
    # The original "shared_mem_bandwidth" kernel was actually a single-accumulator
    # dependent chain (measures LDS latency, not bandwidth); it is now
    # shared_mem_latency and keeps the existing ground truth.
    # block_size is now a real swept param (the kernel matches the HW: 48 KB
    # LDS, block size as a runtime arg). access_pattern is intentionally NOT
    # passed: the conflict kernel's runtime arithmetic still trips CDNA3-emulator
    # gaps, so the sim runs no_conflict only for now (the sample default);
    # conflict ground-truth rows dedup onto the no_conflict sim until the
    # emulator is hardened for the conflict kernel.
    "shared_mem_latency":   {"sample": "shared_mem_latency",   "scaling_flag": "-inner-iters",
                             "params": {"num_blocks": "-num-blocks", "block_size": "-block-size"}},
    # Multi-accumulator shared_mem_bandwidth kernel (independent accumulators,
    # many LDS reads in flight -> measures throughput, not latency). block_size is
    # now a real swept param: the kernel matches the HW (32 KB LDS footprint, block
    # size a runtime arg, reads masked to block_size*UNROLL). access_pattern is NOT
    # passed -- the conflict kernel hangs the CDNA3 emulator (same as
    # shared_mem_latency), so the sim runs no_conflict only until that is fixed.
    "shared_mem_bandwidth": {"sample": "shared_mem_bandwidth", "scaling_flag": "-inner-iters",
                             "params": {"num_blocks": "-num-blocks", "block_size": "-block-size"}},
    # Pass the real benchmark's params so the sim builds the same cacheline-strided
    # chain and derives the same timed-access count (measure_laps x lines, clamped).
    "pointer_chasing_scalar":        {"sample": "pointer_chasing_scalar",        "scaling_flag": "-array-bytes",
                             "params": {"cacheline_bytes": "-cacheline-bytes",
                                        "measure_laps": "-measure-laps", "rng_seed": "-seed"}},
    "pointer_chasing_vector": {"sample": "pointer_chasing_vector", "scaling_flag": "-array-bytes",
                             "params": {"cacheline_bytes": "-cacheline-bytes", "measure_laps": "-measure-laps",
                                        "rng_seed": "-seed", "active_lanes": "-active-lanes",
                                        "num_accesses": "-num-accesses"},
                             "measured_chase": "vector_pointer_chase_kernel"},
    # Launch-overhead microbench. The GT's kernel_ms_mean for empty_kernel is the
    # real launch_sync_us (per-launch round-trip; see summarize_ground_truth.py),
    # so the sim's single empty launch (kernel_time = the model's per-launch
    # overhead) is the comparable quantity.
    "empty_kernel":         {"sample": "empty_kernel",         "scaling_flag": "-num-blocks",
                             "params": {"block_size": "-block-size"}},

    # --- Tier-2: altis ---
    "altis_cfd":            {"sample": "altis_cfd",            "scaling_flag": "-size",  "params": {}},
    "altis_raytracing":     {"sample": "altis_raytracing",    "scaling_flag": "-width",
                             "params": {"height": "-height", "spheres": "-spheres"}},

    # --- Tier-2: heteromark --- DISABLED pending re-port.
    # The MGPUSim aes/fir/pagerank ports run materially DIFFERENT kernel code than
    # the current gpu_benchmarks ground truth (verified by kernel diff): pagerank
    # is CSR SpMV warp-per-row in the sim vs thread-per-vertex power-method
    # upstream (different algorithm); aes uses a different AES-256 formulation; fir
    # uses a history buffer vs shared-mem coefficients. Calibrating against these
    # would compare different kernels. Re-extract the kernels from current
    # gpu_benchmarks tier2/{heteromark_aes,heteromark_fir,heteromark_pagerank}.hip
    # and recompile the HSACO before re-enabling. Mappings kept for that work:
    #   "heteromark_aes":      {"sample": "aes",      "scaling_flag": "-length", "params": {}},
    #   "heteromark_fir":      {"sample": "fir",      "scaling_flag": "-length", "params": {"num_taps": "-taps"}},
    #   "heteromark_pagerank": {"sample": "pagerank", "scaling_flag": "-node",   "params": {"pr_iterations": "-iterations"}},

    # --- Tier-2: npb ---
    # npb_ep DISABLED: real ep_kernel is atomic-contention-bound
    # (atomicAdd into a ~10-bin histogram -> serializes -> scales ~linearly with
    # N). The CDNA3/gfx942 emulator has no global atomics, so the port uses
    # per-thread output (zero contention) and the sim is flat across the whole
    # size sweep -- the trend is unrecoverable here. Re-enable once atomics land.
    # See https://github.com/sarchlab/mgpusim/issues/278
    # "npb_ep":               {"sample": "npb_ep",              "scaling_flag": "-size",   "params": {}},

    # --- Tier-2: parboil ---
    "parboil_cutcp":        {"sample": "parboil_cutcp",       "scaling_flag": "-num-atoms",
                             "params": {"grid_spacing": "-grid-spacing", "cutoff_radius": "-cutoff"}},
    "parboil_lbm":          {"sample": "parboil_lbm",         "scaling_flag": "-grid",
                             "params": {"num_timesteps": "-timesteps", "tau": "-tau"}},
    "parboil_sgemm":        {"sample": "parboil_sgemm",       "scaling_flag": "-size",   "params": {}},
    # parboil_stencil hangs in CDNA3 timing mode (known timing-core bug); kept here
    # for manual runs but excluded from the CI matrix so it can't burn a runner.
    "parboil_stencil":      {"sample": "parboil_stencil",     "scaling_flag": "-size",
                             "params": {"num_timesteps": "-timesteps"}},

    # --- Tier-2: polybench ---
    "polybench_2dconv":      {"sample": "polybench_2dconv",      "scaling_flag": "-size", "params": {}},
    "polybench_2mm":         {"sample": "polybench_2mm",         "scaling_flag": "-size", "params": {}},
    "polybench_3dconv":      {"sample": "polybench_3dconv",      "scaling_flag": "-size", "params": {"filter_size": "-filter-size"}},
    "polybench_3mm":         {"sample": "polybench_3mm",         "scaling_flag": "-size", "params": {}},
    "polybench_correlation": {"sample": "polybench_correlation", "scaling_flag": "-size", "params": {}},
    "polybench_fdtd2d":      {"sample": "polybench_fdtd2d",      "scaling_flag": "-size", "params": {"tmax": "-tmax"}},
    "polybench_gemm":        {"sample": "polybench_gemm",        "scaling_flag": "-size", "params": {}},
    # gramschmidt HANGS in CDNA3 timing mode (stalls even at n=1, in
    # gram_norm_finish/gram_normalize -- a timing-core stall, not the serial
    # reduction). Excluded from the CI matrix. ALSO atomic-dependent: the real
    # gram_norm does atomicAdd(nrm_buf, ...), which the CDNA3 emulator can't model
    # (see https://github.com/sarchlab/mgpusim/issues/278), so it stays dropped on
    # both counts. Kept here only for manual runs.
    "polybench_gramschmidt": {"sample": "polybench_gramschmidt", "scaling_flag": "-m",    "params": {"n": "-n"}},
    "polybench_jacobi2d":    {"sample": "polybench_jacobi2d",    "scaling_flag": "-size", "params": {"tsteps": "-tsteps"}},
    "polybench_mvt":         {"sample": "polybench_mvt",         "scaling_flag": "-size", "params": {}},
    "polybench_syr2k":       {"sample": "polybench_syr2k",       "scaling_flag": "-size", "params": {"inner_size": "-inner-size"}},

    # --- Tier-2: rodinia ---
    "rodinia_backprop":   {"sample": "rodinia_backprop",   "scaling_flag": "-input",     "params": {"hidden": "-hidden", "output": "-output"}},
    "rodinia_gaussian":   {"sample": "rodinia_gaussian",   "scaling_flag": "-size",      "params": {}},
    "rodinia_hotspot":    {"sample": "rodinia_hotspot",    "scaling_flag": "-size",      "params": {"num_iterations": "-iterations"}},
    "rodinia_hotspot3d":  {"sample": "rodinia_hotspot3d",  "scaling_flag": "-size",      "params": {"amb_temp": "-amb-temp", "num_iterations": "-iterations"}},
    "rodinia_lavamd":     {"sample": "rodinia_lavamd",     "scaling_flag": "-num-boxes", "params": {"particles_per_box": "-particles-per-box"}},
    "rodinia_lud":        {"sample": "rodinia_lud",        "scaling_flag": "-size",      "params": {}},
    "rodinia_pathfinder": {"sample": "rodinia_pathfinder", "scaling_flag": "-cols",      "params": {"rows": "-rows"}},
    "rodinia_srad":       {"sample": "rodinia_srad",       "scaling_flag": "-size",      "params": {"num_iterations": "-iterations"}},

    # --- Tier-2: tango ---
    "tango_binomial_options": {"sample": "tango_binomial_options", "scaling_flag": "-options", "params": {"steps": "-steps"}},
    "tango_blackscholes":     {"sample": "tango_blackscholes",     "scaling_flag": "-size",    "params": {}},
}


def sim_cost(scaling_value, ns):
    """Rough proxy for how expensive a config is to SIMULATE: total dynamic work
    ~= grid size x per-thread iterations = num_blocks * threads_per_block * scaling.

    Ordering by real HARDWARE time is work-blind -- HW kernel time floors at
    ~0.5 ms regardless of size, so the "cheapest real" configs include ones that
    are enormous to cycle-accurately simulate (e.g. 4096 blocks x 64 threads).
    Those burn the full PER_RUN_TIMEOUT producing nothing and starve the sweep
    (no results appear). Ordering by simulated work instead runs the
    genuinely fast configs first; the expensive tail (which may time out) runs
    last. Benchmarks that don't pass threads_per_block collapse those configs via
    memoization, so the proxy still orders the distinct sims correctly.
    """
    try:
        s = abs(xparse(scaling_value))
    except (ValueError, TypeError):
        s = 1
    cost = s * ns.get("num_blocks", 1) * ns.get("threads_per_block", 1)
    # Iteration-count params multiply the per-element work, so fold them in too:
    # this keeps the ordering (and the early-stop) monotonic in real sim time when
    # two configs share a scaling value but differ in iteration count.
    for k in ("num_iterations", "iterations", "tsteps", "tmax", "num_timesteps",
              "steps", "passes", "trials", "measure_laps", "inner_iters"):
        v = ns.get(k)
        if v is None:
            continue
        try:
            cost *= max(1, abs(int(v)))
        except (ValueError, TypeError):
            pass
    return cost


def load_configs(ref, benchmark):
    """[(real_ms, scaling_name, scaling_value, non_scaling_dict)] cheapest-to-SIMULATE first."""
    out = []
    with open(ref, newline="") as f:
        for r in csv.DictReader(f):
            if canonical_name(r["benchmark"]) != benchmark:
                continue
            try:
                real = float(r["kernel_ms_mean"])
            except (ValueError, KeyError):
                real = float("inf")
            out.append((real, r["scaling_param_name"], r["scaling_param_value"],
                        parse_ns(r.get("non_scaling_json", "{}"))))
    out.sort(key=lambda c: sim_cost(c[2], c[3]))
    return out


def sample_args(spec, scaling_value, ns):
    """CLI args the sample supports for this config (unsupported gt params dropped).

    The recorded scaling_param_value stays the ground-truth value (for matching);
    only the CLI flag value is transformed via the spec's optional scaling_xform.
    """
    xform = spec.get("scaling_xform")
    sval = xform(scaling_value) if xform else scaling_value
    args = [spec["scaling_flag"], str(sval)]
    for gt_param, flag in spec["params"].items():
        if gt_param in ns:
            args += [flag, str(ns[gt_param])]
    return args


def run_one(binary, args, work_dir, per_run_timeout, measured_chase=None):
    """Run the sample under the per-run timeout; return kernel_time (s) or None."""
    run_dir = tempfile.mkdtemp(dir=work_dir)
    cmd = [binary] + COMMON + args + ["-metric-file-name", "t"]
    if measured_chase:
        cmd.append("-report-kernel-dispatches")
    try:
        subprocess.run(cmd, cwd=run_dir, timeout=per_run_timeout,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except subprocess.TimeoutExpired:
        return "timeout"
    except OSError:
        return None
    db = os.path.join(run_dir, "t.sqlite3")
    if not os.path.exists(db):
        return None
    try:
        con = sqlite3.connect(db)
        if measured_chase:
            try:
                launches = con.execute(
                    "SELECT Kernel, GridX, GridY, GridZ, GroupX, GroupY, GroupZ, EndPS - StartPS "
                    "FROM mgpusim_kernel_dispatches ORDER BY StartPS, TaskID"
                ).fetchall()
            finally:
                con.close()
            if (len(launches) == 2 and launches[0][:-1] == launches[1][:-1]
                    and launches[1][0] == measured_chase and launches[1][-1] > 0):
                return launches[1][-1] / 1e12
            return None
        row = con.execute("SELECT Value FROM mgpusim_metrics "
                          "WHERE What='kernel_time' AND Location='Driver' LIMIT 1;").fetchone()
        con.close()
        return float(row[0]) if row and row[0] is not None else None
    except (sqlite3.Error, ValueError):
        return None


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("benchmark")
    ap.add_argument("out")
    ap.add_argument("--ref", default=os.path.join(SCRIPT_DIR, "mi300x_ground_truth.csv"))
    args = ap.parse_args()

    args.benchmark = canonical_name(args.benchmark)
    spec = SPECS.get(args.benchmark)
    if spec is None:
        sys.exit(f"no sweep spec for benchmark '{args.benchmark}'")
    per_run = int(os.environ.get("PER_RUN_TIMEOUT", "1800"))
    budget = int(os.environ.get("SWEEP_TIMEOUT", "86400"))
    # Configs are ordered cheapest-to-simulate first, so the first config that
    # times out or fails means every remaining config is at least as expensive.
    # Stop there instead of burning a full PER_RUN_TIMEOUT on each remaining
    # (more expensive) config. Set SWEEP_STOP_ON_TIMEOUT=0 for an exhaustive sweep.
    stop_on_timeout = os.environ.get("SWEEP_STOP_ON_TIMEOUT", "1") != "0"
    os.environ.setdefault("CGO_ENABLED", "1")  # timing metrics via the SQLite recorder

    build_dir = tempfile.mkdtemp()
    work_dir = tempfile.mkdtemp()
    binary = os.path.join(build_dir, args.benchmark)
    print(f"Building {spec['sample']} ...")
    subprocess.run(["go", "build", "-o", binary, f"./amd/samples/{spec['sample']}/"],
                   cwd=REPO_ROOT, check=True)

    configs = load_configs(args.ref, args.benchmark)
    out_abs = os.path.abspath(args.out)
    with open(out_abs, "w", newline="") as f:
        f.write("benchmark,scaling_param_name,scaling_param_value,non_scaling_json,kernel_time_s\n")

    print(f"Sweeping {args.benchmark}: {len(configs)} configs "
          f"(per-run {per_run}s, budget {budget}s), cheapest-to-simulate first...")
    start = time.time()
    import json as _json
    cache = {}
    ran = timed_out = failed = 0
    writer_f = open(out_abs, "a", newline="")
    writer = csv.writer(writer_f)
    for i, (real_ms, sname, sval, ns) in enumerate(configs, 1):
        if time.time() - start >= budget:
            print(f"  budget {budget}s reached after {i - 1} configs; stopping early.", flush=True)
            break
        sargs = sample_args(spec, sval, ns)
        key = tuple(sargs)
        cached = key in cache
        kt = cache[key] if cached else run_one(binary, sargs, work_dir, per_run, spec.get("measured_chase"))
        cache[key] = kt
        tag = f"[{i}/{len(configs)}] {sname}={sval} {_json.dumps(ns, separators=(',', ':'))}"
        if isinstance(kt, float):
            writer.writerow([args.benchmark, sname, sval, _json.dumps(ns, separators=(",", ":")), kt])
            writer_f.flush()
            ran += 1
            print(f"  ok      {tag}  sim={kt}s{' (cached)' if cached else ''}", flush=True)
        elif kt == "timeout":
            timed_out += 1
            print(f"  timeout {tag}  (> {per_run}s)", flush=True)
            if stop_on_timeout and not cached:
                print(f"  STOP: timed out; the remaining {len(configs) - i} configs are "
                      f"at least this expensive (cheapest-first order). Skipping them.",
                      flush=True)
                break
        else:
            failed += 1
            print(f"  FAIL    {tag}", flush=True)
            if stop_on_timeout and not cached:
                print(f"  STOP: no metric (sim failure); the remaining {len(configs) - i} "
                      f"configs are more expensive. Skipping them.", flush=True)
                break
    writer_f.close()
    print(f"Done {args.benchmark}: {ran} ok, {timed_out} timed out, {failed} failed. Wrote {out_abs}")
    # Surface a wholly-broken sweep (e.g. a sample that panics for every config) so
    # the matrix child fails and the run isn't silently marked completed with no
    # points for this benchmark.
    if ran == 0:
        sys.exit(f"ERROR: {args.benchmark} produced no metric for any config "
                 f"({timed_out} timed out, {failed} failed).")


if __name__ == "__main__":
    main()
