"""One-time, opt-in repair of the two pre-headline MI300X reports."""

import argparse
import os

import psycopg

from workflow import GROUPS

RUNS = ("mgpusim-mi300x-v5.3.2", "mgpusim-mi300x-v5.3.4")

# Freeze the v5.4.0 split for legacy collection names. Never guess the
# classification of an unexpected benchmark.
FULL = set("""
altis_cfd altis_raytracing heteromark_aes heteromark_fir
parboil_cutcp parboil_lbm parboil_sgemm parboil_stencil
polybench_2dconv polybench_2mm polybench_3dconv polybench_3mm polybench_atax
polybench_bicg polybench_correlation polybench_fdtd2d polybench_gemm
polybench_jacobi2d polybench_mvt polybench_syr2k
rodinia_backprop rodinia_gaussian rodinia_hotspot rodinia_hotspot3d
rodinia_lavamd rodinia_lud rodinia_nw rodinia_pathfinder rodinia_srad
shoc_fft shoc_spmv shoc_stencil2d tango_binomial_options tango_blackscholes
""".split())
MICRO = set("""
cache_latency code_fetch_latency empty_kernel fp16_throughput fp32_throughput
fp64_throughput instruction_cost int32_throughput loop_wait memory_bandwidth
mixbench shared_mem_bandwidth
""".split())


def classify(names):
    unknown = names - FULL - MICRO
    if unknown or not (names & FULL and names & MICRO):
        raise ValueError(f"Unexpected coverage. Unknown benchmarks: {sorted(unknown)}")
    return {name: "full" if name in FULL else "micro" for name in names}


def align(db, key, apply=False):
    if key not in RUNS:
        raise ValueError(f"Not a legacy release: {key}")
    run = db.execute(
        """SELECT id, state FROM cr.runs
           WHERE project_key = 'mgpusim' AND key = %s FOR UPDATE""", (key,)
    ).fetchone()
    if not run or run[1] not in ("completed", "failed"):
        raise ValueError(f"Expected a finished MGPUSim run: {key}")
    rid = run[0]
    groups = db.execute(
        "SELECT id, key, headline FROM cr.groups WHERE run_id = %s ORDER BY key", (rid,)
    ).fetchall()
    if [(name, h) for _, name, h in groups] == [("full", True), ("micro", False)]:
        return "already grouped"
    if len(groups) != 1 or groups[0][1:] != ("mi300x", False):
        raise ValueError(f"Unexpected group layout for {key}")
    old = groups[0][0]
    counts = db.execute(
        """SELECT b.key, count(p.id) FROM cr.benchmarks b
           LEFT JOIN cr.points p ON p.benchmark_id = b.id AND p.group_id = %s
           WHERE b.run_id = %s GROUP BY b.key""", (old, rid)
    ).fetchall()
    plan = classify({name for name, _ in counts})
    # The historical split has exactly two groups, regardless of newer tiers.
    expected = {g: sum(n for name, n in counts if plan[name] == g) for g in ("micro", "full")}
    if not all(expected.values()):
        raise ValueError(f"Empty target group in {key}")
    if apply:
        micro = db.execute(
            """INSERT INTO cr.groups(run_id, key, name, headline)
               VALUES (%s, 'micro', %s, false) RETURNING id""",
            (rid, GROUPS["micro"]["name"]),
        ).fetchone()[0]
        # Both groups need fresh IDs because completed group summaries and
        # pairs are cached by run and group ID. Move both sides of the
        # composite foreign keys together in one PostgreSQL statement.
        db.execute(
            """WITH full_group AS (
                 UPDATE cr.groups SET id = DEFAULT, key = 'full', name = %s, headline = true
                 WHERE id = %s RETURNING id
               ), moved AS (
                 UPDATE cr.plots pl
                 SET group_id = CASE WHEN b.key = ANY(%s) THEN f.id ELSE %s END
                 FROM cr.benchmarks b, full_group f
                 WHERE pl.group_id = %s AND b.id = pl.benchmark_id
                 RETURNING pl.id, pl.group_id
               )
               UPDATE cr.points p SET group_id = m.group_id
               FROM moved m WHERE p.plot_id = m.id AND p.group_id = %s""",
            (GROUPS["full"]["name"], old, sorted(FULL), micro, old, old),
        )
        actual = dict(db.execute(
            """SELECT g.key, count(*) FROM cr.points p JOIN cr.groups g ON g.id = p.group_id
               WHERE g.run_id = %s GROUP BY g.key""", (rid,)
        ).fetchall())
        if actual != expected:
            raise RuntimeError(f"Point counts changed for {key}: {actual} vs {expected}")
        # Preserve the original finish time, progress and state.
        db.execute("UPDATE cr.runs SET revision = revision + 1 WHERE id = %s", (rid,))
    return f"{'Applied' if apply else 'Preview'}: {expected} recorded points"


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--apply", action="store_true", help="Commit both repairs atomically")
    args = parser.parse_args()
    with psycopg.connect(os.environ["CALIBRATION_REPORT_ADMIN_DSN"]) as db:
        result = [(key, align(db, key, args.apply)) for key in RUNS]
    for key, message in result:
        print(key, message)


if __name__ == "__main__":
    main()
