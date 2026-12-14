"""Fetch a pinned archive of the sample's original MI300X code objects."""

import argparse
import hashlib
import os
from pathlib import Path
import subprocess

RELEASES = "https://github.com/sarchlab/gpu_benchmarks/releases/download"
DIGESTS = {
    "tier4": "2a00382563cb49b2dea83d423496fc72c2564ef4bb584550b1f756d304693118",
    "rocblas": "33917cf09d85410efd726818be7b50df19ca91dda8c753da0002e03e768a86fa",
    "miopen": "4324ffc90e08831b2016e86b567ec01a3e79c83aaa74c79d1a0122f4f07f76a6",
    "rocfft": "41d13dd5fa96667f2970960d45edf65c6a7e292e6b7068f9936a2beeccdfd6b0",
    "rocprim": "cb20624bc47592b99eef27aadccbc965b1ee012055e2731e6d5383500771d1c9",
    "rocsparse": "ecf80f2083784cc195ca6fa05b9c000440c8af407cdf61c9a3bcfad0d2d861cd",
}


def release_url(sample):
    tier = "tier4" if sample == "tier4" else "tier3"
    return f"{RELEASES}/{tier}-kernels-v1"


def extract(folder, release, filename, expected):
    archive = folder / filename
    subprocess.run(["curl", "-fsSL", "--retry", "3", "-o", archive, f"{release}/{archive.name}"], check=True)
    with archive.open("rb") as file:
        if hashlib.file_digest(file, "sha256").hexdigest() != expected:
            raise ValueError(f"Wrong SHA256 for {archive.name}")
    dest = folder / "gfx942"
    dest.mkdir()
    subprocess.run(["tar", "-xzf", archive, "-C", dest], check=True)
    return dest


def prepare(sample, folder, env):
    dest = extract(folder, release_url(sample), f"{sample}-10.2-gfx942.tar.gz", DIGESTS[sample])
    with env.open("a") as file:
        print(f"{sample.upper()}_CATALOG={dest}", file=file)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("sample", choices=DIGESTS)
    prepare(parser.parse_args().sample, Path(os.environ["RUNNER_TEMP"]), Path(os.environ["GITHUB_ENV"]))
