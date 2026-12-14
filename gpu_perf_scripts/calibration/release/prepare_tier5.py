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


def prepare(series, baseline, folder, env, output):
    revision, digest = baseline["benchmark_revision"], baseline["archive_sha256"]
    if not re.fullmatch("[0-9a-f]{40}", revision) or not re.fullmatch("[0-9a-f]{64}", digest):
        raise ValueError("Invalid GPU Benchmarks revision or Tier 5 archive digest")
    ids = [case["case"] - FIRST_CASE for case in series["cases"]]
    if series not in baseline["series"] or not ids or min(ids) < 0:
        raise ValueError("Expected one measured inference series")
    dest = extract(folder, f"{RELEASES}/tier5-kernels-v1", "tier5-10.2-gfx942.tar.gz", digest)
    with env.open("a") as f:
        print(f"TIER5_BUNDLE={dest}", file=f)
    with output.open("a") as f:
        print(f"revision={revision}", file=f)
        print("ids=" + " ".join(map(str, ids)), file=f)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("series", type=series_ids)
    idx, = parser.parse_args().series
    selected = read_reference(REFERENCES)["series"][idx]
    with gzip.open(Path(__file__).with_name("mi300x-tier5.json.gz")) as source:
        data = json.load(source)
    prepare(selected, data, Path(os.environ["RUNNER_TEMP"]), Path(os.environ["GITHUB_ENV"]),
            Path(os.environ["GITHUB_OUTPUT"]))
