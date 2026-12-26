"""Release calibration entry points for GitHub Actions."""
import argparse
import json
import os
import sys

import lab_worker
import pool_db
import pool_plan
from pool_worker import worker
import report_db
import slaim_worker
import workflow


def slots(active, rounds, current):
    return list(range(1, min(active, workflow.MAX_PARALLEL)+1)) if current < rounds else []


def plan(device, rounds):
    env = os.environ
    devices = ("mi300x", "mi355x") if device == "both" else (device,)
    keys, active = [], 0
    for target in devices:
        key = workflow.run_key(env.get("TAG"), env["GITHUB_RUN_ID"], target)
        try:
            selected = pool_plan.select(workflow.pool_reference(key), env.get("BENCHMARK"))
            active += report_db.transaction(lambda db: pool_db.seed(
                db, key, selected, env["VERSION"], env["GITHUB_SHA"], rounds,
                allow_completed=device == "both"))
        except Exception as error:
            if len(devices) == 1:
                raise
            print(f"::error::{key} planning failed: {error}", file=sys.stderr)
            continue
        keys.append(key)
        if env.get("GITHUB_STEP_SUMMARY"):
            with open(env["GITHUB_STEP_SUMMARY"], "a") as log:
                print(f"- [{target.upper()} live results]({workflow.SITE_URL}{key})", file=log)
    if not keys:
        raise SystemExit("No calibration pool opened.")
    if len(devices) == 1:
        print(f"run_key={keys[0]}")
        print(f"url={workflow.SITE_URL}{keys[0]}")
    # Finalization reports a partial plan failure after the healthy pool runs.
    print("failed=" + json.dumps(len(keys) != len(devices)))
    print("run_keys=" + json.dumps(keys))
    return active


def summarize(keys, final):
    active = 0
    failed = []
    for key in keys:
        try:
            counts, ready = report_db.transaction(lambda db: pool_db.summary(db, key, final))
        except Exception as error:
            print(f"::error::{key} summary failed: {error}", file=sys.stderr)
            failed.append(key)
            continue
        active += ready
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as log:
            print(f"- {key} configuration counts", json.dumps(counts), file=log)
        if final:
            print(key, counts)
            if counts["state"] == "failed" or "exhausted" in counts:
                failed.append(key)
    # A gate can retry an unavailable pool in the next round alongside
    # healthy work. Finalization always attempts every report before failing.
    if failed and (final or not active):
        raise SystemExit("Incomplete calibration for " + ", ".join(failed))
    return active


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("plan", "worker", "gate", "finalize", "lab-worker", "slaim-worker"))
    parser.add_argument("--device", choices=("mi300x", "mi355x", "both"))
    lab_worker.arguments(parser)
    slaim_worker.arguments(parser)
    parser.add_argument("--rounds", type=int, choices=range(1, 9), default=8)
    parser.add_argument("--round", type=int, default=0)
    parser.add_argument("--slot", type=int)
    parser.add_argument("--started", type=int)
    args = parser.parse_args()
    if args.poll_seconds is None:
        args.poll_seconds = 30 if args.command == "slaim-worker" else 2
    env = os.environ
    if args.command != "plan" and args.device is not None:
        parser.error("--device is only used when planning a pool")
    if args.command == "slaim-worker":
        return slaim_worker.main(args)
    if args.command == "lab-worker":
        return lab_worker.main(args)
    if args.command == "plan":
        active = plan(args.device or "mi300x", args.rounds)
    else:
        keys = json.loads(env["RUN_KEYS"]) if "RUN_KEYS" in env else [env["RUN_KEY"]]
        if not keys or not all(workflow.RUN_KEY.fullmatch(key) for key in keys):
            parser.error("Expected calibration run keys")
        if args.command == "worker":
            return worker(keys, args.started, args.slot)
        final = args.command == "finalize"
        active = summarize(keys, final)
        if final:
            if env.get("PLAN_FAILED") == "true":
                raise SystemExit("Some calibration pools failed to open. See the plan job.")
            return
    print("slots=" + json.dumps(slots(active, args.rounds, args.round)))


if __name__ == "__main__":
    main()
