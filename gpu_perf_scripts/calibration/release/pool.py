"""Release calibration entry points for GitHub Actions."""
import argparse
import json
import os

import lab_worker
import pool_db
import pool_plan
from pool_worker import worker
import report_db
import slaim_worker
import workflow


def slots(active, rounds, current):
    return list(range(1, min(active, workflow.MAX_PARALLEL)+1)) if current < rounds else []


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("plan", "worker", "gate", "finalize", "lab-worker", "slaim-worker"))
    parser.add_argument("--device", choices=("mi300x", "mi355x"))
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
        key = workflow.run_key(env.get("TAG"), env["GITHUB_RUN_ID"], args.device or "mi300x")
        selected = pool_plan.select(workflow.pool_reference(key), env.get("BENCHMARK"))
        report_db.transaction(lambda db: pool_db.seed(
            db, key, selected, env["VERSION"], env["GITHUB_SHA"], args.rounds))
        print(f"run_key={key}")
        print(f"url={workflow.SITE_URL}{key}")
        active = len(selected)
    elif args.command == "worker":
        worker(env["RUN_KEY"], args.started, args.slot)
        return
    else:
        final = args.command == "finalize"
        counts, active = report_db.transaction(
            lambda db: pool_db.summary(db, env["RUN_KEY"], final))
        with open(env["GITHUB_STEP_SUMMARY"], "a") as log:
            print("Configuration counts", json.dumps(counts), file=log)
        if final:
            print(counts)
            if counts["state"] == "failed" or "exhausted" in counts:
                raise SystemExit("Incomplete calibration. See queued and exhausted configurations.")
            return
    print("slots=" + json.dumps(slots(active, args.rounds, args.round)))


if __name__ == "__main__":
    main()
