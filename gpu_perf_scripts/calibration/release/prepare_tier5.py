"""Fetch inference plans and select the upstream inputs for one release series."""

import argparse
import gzip
import json
import os
from pathlib import Path
import re

from build_tier5_reference import FIRST_CASE
from prepare_gfx942 import RELEASES, extract
from workflow import REFERENCES, read_reference, series_ids


def replay_case(case):
    # Recollection changes the warmer and the duration of each dispatch.
    # Keep the full plan, ordered launch geometry and expected-output digest.
    replay = case.copy()
    replay.pop("clock_warmup", None)
    replay.pop("vector_add_warmup", None)
    replay.pop("wave_clock", None)
    replay.pop("repetitions", None)
    replay["launches"] = [launch[:-1] for launch in case["launches"]]
    return replay


def same_replay(series, pinned):
    if dict(series, cases=None) != dict(pinned, cases=None):
        return False
    # The release can leave out some of the measured sizes.
    selected = [replay_case(case) for case in series["cases"]]
    return selected == [case for case in map(replay_case, pinned["cases"]) if case in selected]


def prepare(series, baseline, folder, env, output):
    ids = [case["case"] - FIRST_CASE for case in series["cases"]]
    if not ids or min(ids) < 0 or not any(same_replay(series, row) for row in baseline["series"]):
        raise ValueError("Expected one measured inference series")
    fetch(ids, baseline, folder, env, output)


def fetch(ids, baseline, folder, env, output):
    revision, digest = baseline["weights_revision"], baseline["archive_sha256"]
    if not re.fullmatch("[0-9a-f]{40}", revision) or not re.fullmatch("[0-9a-f]{64}", digest):
        raise ValueError("Invalid GPU Benchmarks revision or Tier 5 archive digest")
    dest = extract(folder, f"{RELEASES}/tier5-kernels-v2", "tier5-10.2-gfx942.tar.gz", digest)
    with env.open("a") as f:
        print(f"TIER5_BUNDLE={dest}", file=f)
    with output.open("a") as f:
        print(f"revision={revision}", file=f)
        print("ids=" + " ".join(map(str, ids)), file=f)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("series", type=series_ids)
    idx, = parser.parse_args().series
    if "MGPUSIM_TIER5_META" in os.environ:
        # Prebuilt nodes receive just the pinned artifact IDs and selected case.
        fetch([int(os.environ["MGPUSIM_TIER5_ID"])], json.loads(os.environ["MGPUSIM_TIER5_META"]),
              Path(os.environ["RUNNER_TEMP"]), Path(os.environ["GITHUB_ENV"]),
              Path(os.environ["GITHUB_OUTPUT"]))
        raise SystemExit(0)
    selected = read_reference(REFERENCES)["series"][idx]
    with gzip.open(Path(__file__).with_name("mi300x-tier5.json.gz")) as source:
        data = json.load(source)
    prepare(selected, data, Path(os.environ["RUNNER_TEMP"]), Path(os.environ["GITHUB_ENV"]),
            Path(os.environ["GITHUB_OUTPUT"]))
