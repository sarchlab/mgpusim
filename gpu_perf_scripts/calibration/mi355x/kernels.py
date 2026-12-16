"""Rebuild or check the MI355X fixture and probe its timed instructions."""

import argparse
import csv
import gzip
import hashlib
import io
import json
import re
import shutil
import subprocess
import tempfile
from collections import Counter, defaultdict
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
# rocm/dev-ubuntu-24.04:7.2.4
IMAGE = "rocm/dev-ubuntu-24.04@sha256:bdc8e61026cbb844ede93d44d2c50055f51ebb2041906b60182bf3bee3139054"
RUNTIME = "memory_bandwidth"
TRACE_TO_ELF = {
    "VGPR_Count": "vgpr_count",
    "Accum_VGPR_Count": "agpr_count",
    "SGPR_Count": "sgpr_count",
    "LDS_Block_Size": "group_segment_fixed_size",
    "Scratch_Size": "private_segment_fixed_size",
}


def object_path(name, tier):
    package = name.replace("_", "/", 1) if tier == 2 else "microbench/" + name
    package = {
        "microbench/pointer_chasing_scalar": "microbench/cachelatency",
        "polybench/2dconv": "polybench/conv2d", "polybench/3dconv": "polybench/conv3d",
        "polybench/2mm": "polybench/twomm", "polybench/3mm": "polybench/threemm",
    }.get(package, package.replace("_", ""))
    directory = ROOT / "amd" / "benchmarks" / package
    if not (directory / "kernels_gfx942.hsaco").is_file():
        raise ValueError(f"missing gfx942 sibling for {name}")
    return directory / "kernels_gfx950.hsaco"


def prepare(tmp, targets, source, revision):
    # Give the offline toolchain a scratch directory only. Keep the original
    # HIP translation units, flags and headers from the pinned Makefiles.
    if source:
        subprocess.run(["git", "-C", source, "archive", "-o", tmp / "source.tar",
                        revision, "common_hip", "tier1", "tier2"], check=True)
    else:
        for name, tier in targets.items():
            shutil.copyfile(object_path(name, tier), tmp / f"{name}.hsaco")
    (tmp / "targets").write_text("".join(f"{name} {tier}\n" for name, tier in targets.items()))
    subprocess.run([
        "docker", "run", "--rm", "--platform", "linux/amd64", "--network", "none",
        "--ulimit", "stack=-1:-1", "-v", f"{tmp}:/work", "-w", "/work", IMAGE,
        "bash", "-ec", """
export PATH=/opt/rocm/llvm/bin:$PATH
# Keep root-owned build directories off the host volume so its owner can clean up.
if test -f source.tar; then tar xf source.tar -C /tmp; fi
while read -r name tier; do
    if test -f source.tar; then
        dir="/tmp/tier$tier/$name/hip"
        make -B -C "$dir" PLATFORM=rocm CC="hipcc --offload-arch=gfx950 -fuse-cuid=none --genco"
        clang-offload-bundler --type=o --unbundle --targets=hipv4-amdgcn-amd-amdhsa--gfx950 \\
            --input="$dir/$name" --output="$name.hsaco"
    fi
    llvm-readelf -hnWs "$name.hsaco" > "$name.info"
    llvm-objdump -d -C "$name.hsaco" > "$name.s"
done < targets
"""], check=True)


def metadata(text):
    for pattern in (r"Machine:\s+EM_AMDGPU", r"Type:\s+DYN", r"Flags:.*\bgfx950\b",
                    r"amdhsa.target:\s+amdgcn-amd-amdhsa--gfx950\b"):
        if not re.search(pattern, text):
            raise ValueError(f"expected a linked gfx950 device image ({pattern})")
    # Match entries to demangled objdump labels by ELF address. The symbol
    # sizes (not the next label) bound the code, excluding alignment padding.
    functions = {symbol: (int(addr, 16), int(size)) for addr, size, symbol in
                 re.findall(r"\d+: ([0-9a-f]+)\s+(\d+) FUNC\s+GLOBAL\s+\w+\s+\d+ (\S+)", text)}
    kernels = {}
    for block in re.split(r"^  - (?=\.agpr_count:)", text, flags=re.M)[1:]:
        fields = dict(re.findall(r"^ *\.(\w+): +(\S+)", block, re.M))
        name = fields["name"]
        if fields["symbol"] != name + ".kd" or fields["wavefront_size"] != "64":
            raise ValueError(f"unexpected kernel descriptor for {name}")
        address, size = functions[name]
        kernels[address] = (size, fields)
    return kernels


def disassemble(tmp, name, timed):
    kernels = metadata((tmp / f"{name}.info").read_text())
    found = {}
    code = None
    for line in (tmp / f"{name}.s").read_text().splitlines():
        label = re.fullmatch(r"([0-9a-f]+) <(.+)>:", line)
        if label:
            addr, symbol = label.groups()
            if code is not None:
                raise ValueError(f"truncated disassembly before {symbol}")
            if symbol not in timed:
                continue
            pc = int(addr, 16)
            size, fields = kernels[pc]
            end = pc + size
            code = []
            found[symbol] = (fields, code)
        elif code is not None and line.strip():
            mnemonic = line.split()[0]
            location, words = line.split("//")[1].split(":", 1)
            if int(location, 16) != pc:
                raise ValueError(f"disassembly gap in {name} at {pc:x}")
            data = b"".join(int(word, 16).to_bytes(4, "little")
                            for word in re.findall(r"\b[0-9A-F]{8}\b", words.partition("<")[0]))
            code.append((mnemonic, data.hex()))
            pc += len(data)
            if pc == end:
                code = None
    if code is not None or found.keys() != timed.keys():
        raise ValueError(f"missing or incomplete timed kernels for {name}: {timed.keys() - found.keys()}")
    return found


def probe(instructions):
    encodings = sorted({data for _, data in instructions})
    result = subprocess.run(["go", "run", HERE / "decode.go"], cwd=ROOT, check=True,
                            text=True, input="\n".join(encodings) + "\n", stdout=subprocess.PIPE)
    return dict(zip(encodings, result.stdout.splitlines(), strict=True))


def tsv(rows):
    output = io.StringIO()
    csv.writer(output, delimiter="\t", lineterminator="\n").writerows(rows)
    return output.getvalue().encode()


def reports(tmp, reference):
    if reference["resource_columns"] != list(TRACE_TO_ELF):
        raise ValueError("unexpected profiler resource columns")
    elf_columns = TRACE_TO_ELF.values()
    launches = defaultdict(Counter)
    groups = defaultdict(int)
    for series in reference["series"]:
        name = series["benchmark"]
        for case in series["cases"]:
            for symbol, _, _, _, x, y, z, _ in case["launches"]:
                launches[name][symbol] += 1
                groups[name, symbol] = max(groups[name, symbol], x * y * z)

    rows = [["benchmark", "kernel", "launches", "max_observed_workgroup", *reference["resource_columns"],
             "object_sha256", "elf_symbol", "max_flat_workgroup_size", "kernarg_segment_size",
             *elf_columns, "unequal_fields"]]
    counts = Counter()
    owners = defaultdict(set)
    for name, symbols in sorted(launches.items()):
        timed = reference["trace_resources"][name]
        if timed.keys() != symbols.keys():
            raise ValueError(f"inconsistent resource records for {name}")
        if name == RUNTIME and set(symbols) != {"__amd_rocclr_copyBuffer"}:
            raise ValueError("unexpected runtime kernel")
        if name != RUNTIME:
            kernels = disassemble(tmp, name, timed)
            digest = hashlib.sha256((tmp / f"{name}.hsaco").read_bytes()).hexdigest()
        for symbol, n in sorted(symbols.items()):
            observed = timed[symbol]
            if len(observed) != len(TRACE_TO_ELF):
                raise ValueError(f"unexpected resource count for {name} {symbol}")
            max_group = groups[name, symbol]
            row = [name, symbol, n, max_group, *observed]
            if name == RUNTIME:
                rows.append(row + [""] * (len(rows[0]) - len(row) - 1) + ["runtime_only"])
                continue
            fields, code = kernels[symbol]
            limit = int(fields["max_flat_workgroup_size"])
            if max_group > limit:
                raise ValueError(f"workgroup exceeds the ELF limit for {name} {symbol}")
            metadata_counts = [int(fields[k]) for k in elf_columns]
            differences = [k for k, a, b in zip(elf_columns, observed, metadata_counts) if a != b]
            rows.append([*row, digest, fields["name"], limit, fields["kernarg_segment_size"],
                         *metadata_counts, ",".join(differences)])
            counts.update(code)
            for instruction in code:
                owners[instruction].add(name)

    decoded = probe(counts)
    usage = Counter()
    benchmarks = defaultdict(set)
    for (mnemonic, data), count in counts.items():
        pair = mnemonic, decoded[data]
        usage[pair] += count
        benchmarks[pair].update(owners[mnemonic, data])
    isa = [["gfx950_mnemonic", "cdna3_decode", "static_instructions", "benchmarks"]]
    for pair, count in sorted(usage.items()):
        isa.append([*pair, count, ",".join(sorted(benchmarks[pair]))])
    return {"kernels.tsv": tsv(rows), "isa.tsv": tsv(isa)}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", type=Path, help="git repository for rebuilding from GPU Benchmarks")
    parser.add_argument("--update", action="store_true", help="write outputs instead of comparing")
    args = parser.parse_args()
    with gzip.open(HERE / "reference.json.gz", "rt") as f:
        reference = json.load(f)
    targets = {s["benchmark"]: {"micro": 1, "full": 2}[s["kind"]]
               for s in reference["series"] if s["benchmark"] != RUNTIME}
    with tempfile.TemporaryDirectory() as directory:
        tmp = Path(directory).resolve()
        prepare(tmp, targets, args.source, reference["benchmark_revision"])
        artifacts = {HERE / name: data for name, data in reports(tmp, reference).items()}
        if args.source:
            for name, tier in targets.items():
                artifacts[object_path(name, tier)] = (tmp / f"{name}.hsaco").read_bytes()
        for path, data in artifacts.items():
            if args.update:
                path.write_bytes(data)
            elif path.read_bytes() != data:
                raise ValueError(f"out of date: {path}")
        print(f"Validated {len(targets)} gfx950 objects and two reports")


if __name__ == "__main__":
    main()
