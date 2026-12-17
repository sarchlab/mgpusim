"""Run the two-GPU Vector Add tutorial from the repository root with Python 3."""
import json
from pathlib import Path
import sqlite3
import subprocess
import tempfile


def overlay(directory, interleaved):
    """Replace files for this build only. Never edit the checkout."""
    files = {}

    def edit(path, changes):
        text = Path(path).read_text()
        for before, after in changes:
            if text.count(before) != 1:
                raise ValueError(f"Check tutorial against {path}: {before!r}")
            text = text.replace(before, after)
        target = directory / Path(path).name
        target.write_text(text)
        files[str(Path(path).resolve())] = str(target)

    edit("amd/samples/sample/setup.go", [
        ("WithMI300XProfilerPass(r.MI300XProfilerPass)", """WithMI300XProfilerPass(r.MI300XProfilerPass)
	pages := timingconfig.DefaultPageTableSpec()
	pages.Log2PageSize = 12
	b = b.WithPageTable(pages)"""),
    ])
    edit("amd/benchmarks/amdappsdk/vectoradd/vectoradd.go", [
        ("fixed at 64x1x1", "fixed at 1024x1x1"),
        ("wgSizeX := uint16(64)", "wgSizeX := uint16(1024)"),
        ("[3]uint16{64, 1, 1}", "[3]uint16{wgSizeX, wgSizeY, wgSizeZ}"),
    ])
    # Use four slots per GPU even though the grid is smaller than one GPU's CU count.
    edit("amd/driver/driver.go", [
        ("""	totalCU := 0
	for _, gpu := range cmd.GPUs {
		totalCU += r.DeviceCUCount(gpu)
	}
""", ""),
        ("end := min(totalWG, first+((totalWG-1)/uint64(totalCU)+1)*uint64(r.DeviceCUCount(gpu)))",
         "end := totalWG * uint64(i+1) / uint64(len(cmd.GPUs))"),
    ])
    if interleaved:
        edit("amd/kernels/gridbuilder.go", [
            ("b.spawnWorkItems(wg)", """if b.selection.MultiMemberUnifiedGPU {
		first := int(b.selection.First)
		if x != 8 || y != 1 || b.packet.GridSizeZ != 1 ||
			(first != 0 && first != 4) || b.selection.End != b.selection.First+4 {
			panic("tutorial expects two partitions of four workgroups")
		}
		slot := wg.IDX - first
		member := first / 4
		wg.IDX = 2*slot + member
	}
	b.spawnWorkItems(wg)"""),
        ])

    spec = directory / "overlay.json"
    spec.write_text(json.dumps({"Replace": files}))
    return spec


def run(directory, policy):
    spec = overlay(directory, policy == "interleaved")
    binary = directory / "vectoradd"
    subprocess.run(["go", "build", "-overlay", str(spec), "-o", str(binary),
                    "./amd/samples/vectoradd"], check=True)
    subprocess.run([str(binary), "-gpu=mi300x", "-arch=cdna3", "-timing",
                    "-verify", "-disable-rtm", "-unified-gpus=1,2",
                    "-width=1024", "-height=8", "-report-rdma-transaction-count",
                    "-magic-memory-copy", "-metric-file-name=" + policy],
                   cwd=directory, check=True)
    with sqlite3.connect(directory / (policy + ".sqlite3")) as db:
        time, count, engines = db.execute("""
            SELECT max(CASE WHEN What='kernel_time' AND Location='Driver'
                            THEN Value END) * 1e6,
                   sum(CASE WHEN What='outgoing_trans_count' THEN Value END),
                   count(CASE WHEN What='outgoing_trans_count' THEN 1 END)
            FROM mgpusim_metrics
        """).fetchone()
    if engines != 2 or time is None or time <= 0:
        raise RuntimeError("Expected two RDMA engines and a driver timing")
    print(f"{policy:12} {time:.3f} us   {count:.0f} outgoing requests", flush=True)


if __name__ == "__main__":
    for name in ("contiguous", "interleaved"):
        with tempfile.TemporaryDirectory() as tmp:
            run(Path(tmp).resolve(), name)
