"""One unprivileged SLAIM task. No access to the queue or report database."""
import json
import os
from pathlib import Path
import sys
import time
from types import SimpleNamespace

import pool_worker
import workflow


def run(root, key, series_id, index, budget):
    case = json.loads(os.environ.pop("MGPUSIM_CASE"))
    # Keep Go, fixture setup and the simulator in SLAIM's process group so
    # cancelling a task also kills its children. Setup has its own deadline.
    binary, env = pool_worker.prepare(root, SimpleNamespace(series=series_id),
                                      case["sample"], case, time.monotonic() + 3600)
    start = time.monotonic()
    result = workflow.run_case(binary, case, root/"output", budget, env=env,
                               recover_prefix=False, device=case["device"], raise_on_interrupt=True)
    return {"run": key, "series": series_id, "index": index,
            "seconds": time.monotonic()-start, "result": result}


if __name__ == "__main__":
    _, run_key, series, case_index, seconds = sys.argv
    output = run(Path.cwd(), run_key, int(series), int(case_index), int(seconds))
    Path("../result.json").write_text(json.dumps(output, allow_nan=False))
