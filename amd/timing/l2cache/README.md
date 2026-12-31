# Testing the private CDNA L2

Two differences from Akita v5.7.3 affect completion. A fill requested only
by one local instruction translator can reply before bank installation
finishes. The bank and way remain occupied until installation completes.
For both ordinary and forwarded fills, `Drain` also waits for dirty
evictions queued in the write buffer or awaiting a lower-memory reply.

Run `go test ./amd/timing/l2cache` for MGPUSim's instruction forwarding and
control tests. To compare the ordinary cache path with its Akita v5.7.3
origin, run the following from the MGPUSim repository root with Python 3,
the Go toolchain required by `go.mod` and the test dependencies already
in the Go module cache.

The temporary module uses an import path under Akita's `mem/cache` so the
original tests can import their internal fixtures. It adapts only the package
name and the local maintenance state name. The module cache and the repository
stay unchanged. The upstream fixtures omit the XCD directory, so these tests
exercise ordinary write-back behavior.

```sh
GOWORK=off GOPROXY=off python3 - <<'PY'
from pathlib import Path
from shutil import copyfile
from subprocess import check_output, run
from tempfile import TemporaryDirectory

root = Path.cwd()
akita = "github.com/sarchlab/akita/v5"
mgpusim = "github.com/sarchlab/mgpusim/v5"
cache = Path(check_output(["go", "env", "GOMODCACHE"], text=True).strip())
upstream = cache / (akita + "@v5.7.3") / "mem/cache/writeback"
tests = sorted(upstream.glob("*_test.go"))
if len(tests) != 22:
    raise SystemExit(f"Expected 22 Akita test files in {upstream}, found {len(tests)}")

with TemporaryDirectory() as tmp:
    work = Path(tmp)
    for name in ("go.mod", "go.sum"):
        copyfile(root / name, work / name)
    run(["go", "mod", "edit", "-module=" + akita + "/mem/cache/l2compat",
         "-require=" + mgpusim + "@v5.0.0", "-replace=" + mgpusim + "=" + str(root)],
        cwd=work, check=True)
    for path in (root / "amd/timing/l2cache").glob("*.go"):
        if not path.name.endswith("_test.go"):
            copyfile(path, work / path.name)
    for path in tests:
        text = path.read_text().replace("package writeback", "package l2cache")
        text = text.replace('"' + akita + '/mem/cache/internal/maintenance"', "")
        (work / path.name).write_text(text.replace("maintenance.State{}", "maintenanceState{}"))
    run(["go", "test", "-mod=mod", "-count=1", "-v", "."], cwd=work, check=True)
PY
```

Expect 73 top-level tests to pass with no skips on Akita v5.7.3.
