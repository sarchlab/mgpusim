"""Import the sealed, five-process MI300X wave-clock capture.

Run on the extracted private backup. Only the public reference, dispatch
identities and content-addressed replay material are written to --output.
"""
import argparse
import csv
import gzip
import shutil
import subprocess
import io
import json
import re
import tarfile
import tempfile
from collections import defaultdict
from pathlib import Path
from statistics import median
import zipfile

import build_wave_images

import build_empty_streams_reference as streams
import empty_streams
import workflow

SELECTION = "47c66a624e1e48b425d0e69299e2cbf02eb4d4943b0676385425199166a1512a"
COLLECTORS = {
    "original": "34b0d697cf55142ed3d70f71875d71fab1610446",
    "isolated": "804e034847582e6cb69679907bd5284d10d81216",
    "streams": "12ef9d6a1a40cf9c59b584d40fd89b45f0290bc1",
}
# These sweeps repeat one result many times and cost thousands of core hours.
# Keep the points that give the same result. Parameter "x" is the scaling value.
SWEEPS = {
    "mixbench": {"x": (1, 8, 64)},
    "parboil_cutcp": {"x": (5000, 20000), "cutoff_radius": (8, 12)},
}
FIELDS = ("kernel_symbol", "source_sha256", "object_sha256", "private_segment_size",
          "group_segment_size", "kernarg_storage", "wave_log_storage")


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def encode(value):
    return json.dumps(value, separators=(",", ":"), allow_nan=False).encode()


def write(target, data):
    with target.open("wb") as file, gzip.GzipFile(filename="", fileobj=file, mode="wb", mtime=0) as out:
        out.write(encode(data))


def read_archive(path, objects, *, primers=False):
    """Pick known evidence files only. Never unpack an archive path."""
    evidence = {}
    # Filter the thousands of per-round log files with libarchive before
    # parsing the much smaller evidence set. No archive entry is extracted.
    tar = shutil.which("bsdtar") or "tar"
    keep = ["clock-objects/*", "*/verified.json*", "*/slot-evidence.jsonl", "*/physical-launches.jsonl"]
    if primers:
        keep.extend(["*/plan.json", "*/runs.jsonl", "*/clock_kernel_trace.csv"])
    data = subprocess.check_output([tar, "-cf", "-", *("--include="+p for p in keep), "@"+str(path)])
    with tarfile.open(fileobj=io.BytesIO(data)) as archive:
        for member in archive:
            if not member.isfile():
                continue
            name = member.name
            if re.fullmatch(r"clock-objects/[0-9a-f]{64}(?:\.(?:json|hsaco)|-\d+-[0-9a-f]{64}\.idx)", name):
                target = objects / Path(name).name
                if not target.exists():
                    with target.open("wb") as stream:
                        stream.write(archive.extractfile(member).read())
            elif (name.endswith(("/verified.json", "/verified.jsonl.gz", "/slot-evidence.jsonl",
                                 "/physical-launches.jsonl")) or
                  primers and name.endswith(("/plan.json", "/runs.jsonl", "/clock_kernel_trace.csv"))):
                require(name not in evidence, f"Duplicate member {name}")
                evidence[name] = archive.extractfile(member).read()
    return evidence


def slot(case, evidence, ns):
    rows = sorted(evidence["measured"], key=lambda r: r["rep"])
    require([r["rep"] for r in rows] == [1, 2, 3, 4, 5], "Bad placement rounds")
    rep = evidence["median_rep"]
    require(1 <= rep <= 5 and rows[rep-1]["duration_ns"] == ns == median(r["duration_ns"] for r in rows),
            "Wrong placement round")
    case.update(measured_slots=[r["slot"] for r in rows], replay_rep=rep)
    case["args"] = [f"-slot={rows[rep-1]['slot']}" if a.startswith("-slot=") else a for a in case["args"]]
    require(case["args"] == evidence["args"], "Wrong placement arguments")


def primer_records(evidence, folder):
    plan = {r["case"]: r["source_case"] for r in json.loads(evidence[folder+"plan.json"])}
    runs = defaultdict(dict)
    for raw in evidence[folder+"runs.jsonl"].splitlines():
        row = json.loads(raw)
        key, rep = plan[row["case"]], row["rep"]
        require(row["status"] == "ok" and rep not in runs[key], "Unverified primer")
        data = evidence[folder+row["trace_dir"]+"/clock_kernel_trace.csv"]
        trace = []
        for e in csv.DictReader(io.StringIO(data.decode())):
            if e["Kernel_Symbol"].startswith("__amd_rocclr_"):
                continue
            require(e["GPU_Arch"] == "gfx942" and e["Wave_Log_Storage"] == "gpu-coarse", "Bad primer")
            entry = {k.lower(): int(v) if k.endswith("Segment_Size") else v
                     for k, v in e.items() if k.lower() in FIELDS}
            for field, prefix in (("grid", "Grid_Size_"), ("workgroup", "Workgroup_Size_")):
                entry[field] = [int(e[prefix+dim]) for dim in "XYZ"]
            trace.append(entry)
        runs[key][rep] = trace
    for key, rows in runs.items():
        require(sorted(rows) == [1, 2, 3, 4, 5] and all(r == rows[1] for r in rows.values()), "Unstable primer")
        yield key, rows[1]


def fixed_streams(root, selected, objects):
    medians, images = defaultdict(dict), {}
    source = streams.digest(streams.SOURCE)
    for row in streams.csv_rows(root/"streams/measured-positions.csv"):
        seq = row["launch_sequence"]
        config = empty_streams.Config(int(row["num_blocks"]), int(row["block_size"]), int(row["stream_index"]),
                                      row["sync_mode"] or "each", 1 if row["family"] == "single" else 3,
                                      seq, row["fence_scope"])
        pos = int(row["ordinal"])
        require(row["archive_sha256"] in selected and 1 <= pos <= config.launch_count and
                pos not in medians[config], "Invalid stream measurement")
        symbol = empty_streams.SYMBOL[config.sequence()[pos-1]]
        digest = row["object_sha256"]
        if symbol not in images:
            images[symbol] = streams.pack_image(objects, symbol, digest, source)
        values = [int(row[f"rep{i}_ns"]) for i in range(1, 6)]
        require(images[symbol]["sha256"] == digest and all(map(empty_streams.valid_ns, values)) and
                median(values) == int(row["median_ns"]), "Invalid fixed-stream median")
        medians[config][pos] = median(values)
    measurements = [dict(config=c._asdict(), duration_ns=[ns[i] for i in range(1, c.launch_count+1)])
                    for c, ns in sorted(medians.items())]
    data = dict(format=empty_streams.FORMAT, gpu="MI300X", repetitions=5, vector_add_warmup=False,
                pilot=False, revision=COLLECTORS["streams"], images=images, measurements=measurements)
    empty_streams.series(data, allow_pilot=False)
    return data


class DispatchIndex:
    """Intern symbols and geometry separately, then keep only ordered IDs."""
    def __init__(self):
        self.symbols, self.shapes, self.manifests = {}, {}, {}

    def intern(self, entries):
        ids = []
        for e in entries:
            name = tuple(e[k] for k in FIELDS)
            kernel = self.symbols.setdefault(name, len(self.symbols))
            shape = (kernel, *e["grid"], *e["workgroup"])
            ids.append(self.shapes.setdefault(shape, len(self.shapes)))
        return self.manifests.setdefault(tuple(ids), len(self.manifests))

    def export(self):
        return dict(symbols=[dict(zip(FIELDS, t)) for t in self.symbols], shapes=list(self.shapes),
                    manifests=list(self.manifests))


def import_cases(root, selected, objects, cases, plans, index):
    by_file = defaultdict(dict)
    for row in selected:
        key = (row["benchmark"], int(row["case"]))
        require(row["batch"] == str(plans[key]["batch"]), "Incorrect batch")
        by_file[row["source"]][key] = row["archive_sha256"]
    for rel, chosen in sorted(by_file.items()):
        path = root / rel
        require(set(chosen.values()) == {streams.digest(path)}, f"Incorrect archive hash {rel}")
        batch = int(path.name.split("-")[1])
        folder = "work/" + path.name[:-7] + "/"
        has_primer = batch in (99, 103, 104, 105, 108)
        raw = read_archive(path, objects, primers=has_primer)
        info = json.loads(raw[folder+"verified.json"])
        require(info["sha"] == COLLECTORS[rel.split("/")[0]] and info["failed"] == 0 and
                info["good"] == 5*info["total_configs"] == 5*info["completed_configs"], f"Bad seal {rel}")
        capture = folder+"capture/"
        primers = dict(primer_records(raw, capture)) if has_primer else {}
        placements, copies = {}, {}
        if batch == 107:
            placements = {r["case"]: r for r in map(json.loads, raw[capture+"slot-evidence.jsonl"].splitlines())}
        if batch == 298:
            for r in map(json.loads, raw[capture+"physical-launches.jsonl"].splitlines()):
                if r["role"] == "runtime":
                    require(r["kernel_symbol"] == "__amd_rocclr_copyBuffer" and r["physical_launch"] == 1
                            and r["case"] not in copies, "Unexpected runtime dispatch")
                    copies[r["case"]] = r
            require(len(copies) == 16, "Missing SpGEMM copy evidence")
        images = set(info["objects"])
        for line in gzip.GzipFile(fileobj=io.BytesIO(raw[folder+"verified.jsonl.gz"])):
            row = json.loads(line)
            key = row["benchmark"], row["case"]
            if key not in chosen:
                continue
            chosen.pop(key)
            p = plans.pop(key)
            case = cases[key]
            require(row["signature"] == p["signature"] and row["repetitions"] == 5 and
                    case["args"] == p["args"] and len(row["events"]) == len(case["launches"]) > 0, key)
            trace = []
            for event, real, expected in zip(row["events"], case["launches"], p["expected"], strict=True):
                require(real[:-1] == expected and event["gpu_arch"] == "gfx942" and
                        event["wave_log_storage"] == "gpu-coarse" and empty_streams.valid_ns(event["duration_ns"])
                        and event["object_sha256"] in images, (key, "measurement"))
                real[-1] = event["duration_ns"]
                trace.append(dict({k: event[k] for k in FIELDS}, grid=expected[1:4], workgroup=expected[4:7]))
            if batch == 107:
                slot(case, placements[row["case"]], case["launches"][0][-1])
            if row["case"] in copies:
                case["runtime_prefix"] = copies.pop(row["case"])
            setup = 1 if batch in (104, 105) else p["setup"]
            if setup:
                full = primers[p["collector_case"]]
                require(full[setup:] == trace, (key, "primer"))
                trace = full
            case.update(repetitions=5, vector_add_warmup=False, wave_clock={"manifest": index.intern(trace)})
        require(not chosen and not copies, f"Missing selected configurations {rel}")


def shrink(series):
    """Keep only the selected configurations of the benchmarks in SWEEPS."""
    for row in series:
        keep = SWEEPS.get(row["benchmark"], {})
        cases = [case for case in row["cases"]
                 if all(dict(row["parameters"], x=case["x"])[name] in values for name, values in keep.items())]
        if cases:
            yield dict(row, cases=cases)


def build(root, objects, output):
    selected = root/"manifests/baseline-selection.csv"
    require(streams.digest(selected) == SELECTION, "Unexpected selection")
    rows = list(streams.csv_rows(selected))
    files = {r["source"]: r["archive_sha256"] for r in rows if r["benchmark"] == "empty_kernel"}
    for rel, digest in sorted(files.items()):
        require(streams.digest(root/rel) == digest, f"Wrong stream archive {rel}")
        read_archive(root/rel, objects)
    fixed = fixed_streams(root, set(files.values()), objects)
    write(output/"mi300x-empty-streams.json.gz", fixed)
    template = workflow.read_reference(workflow.reference_paths("v1.4"))
    series = [s for s in template["series"] if s["benchmark"] != "empty_kernel"]
    cases = {(s["benchmark"], c["case"]): c for s in series for c in s["cases"]}
    with gzip.open(root/"original/payload/expected/all.json.gz") as file:
        plans = {(c["benchmark"], c["case"]): c for group in json.load(file).values()
                 for c in group if c["benchmark"] != "empty_kernel"}
    require(cases.keys() == plans.keys() and len(cases) == 44887, "Unexpected configuration grid")
    index = DispatchIndex()
    import_cases(root, (r for r in rows if r["benchmark"] != "empty_kernel"), objects, cases, plans, index)
    require(not plans and sum(len(c["launches"]) for c in cases.values()) == 938775, "Incomplete capture")
    series = list(shrink(series))
    write(output/"mi300x-wave-clock.json.gz", dict(series=series, collectors=COLLECTORS, selection=SELECTION))
    write(output/"mi300x-wave-manifests.json.gz", index.export())


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("backup", type=Path)
    cli.add_argument("sources", type=Path, help="Verified input ELFs, named by SHA-256, in one zip")
    cli.add_argument("--output", type=Path, default=Path(__file__).parent)
    args = cli.parse_args()
    with tempfile.TemporaryDirectory() as scratch:
        with (zipfile.ZipFile(Path(scratch)/"objects.zip", "w", compression=zipfile.ZIP_DEFLATED,
                              compresslevel=1) as material, zipfile.ZipFile(args.sources) as source):
            objects = zipfile.Path(material)
            build(args.backup, objects, args.output)
            build_wave_images.build(args.output, zipfile.Path(source), objects)
