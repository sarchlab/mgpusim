"""Run configurations sequentially on a SLAIM node without database access."""
import base64
from http.client import HTTPSConnection, HTTPException
import json
import os
from pathlib import Path
import ssl
import sys
from tempfile import TemporaryDirectory
import time
from types import SimpleNamespace
from urllib.parse import urlsplit
import zlib

import pool_worker
import workflow


def upload(url, cert, token, batch, body):
    target = urlsplit(url)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
    tls.load_verify_locations(cadata=cert)
    for delay in (0, 1, 3):
        time.sleep(delay)
        conn = HTTPSConnection(target.hostname, target.port, context=tls, timeout=20)
        try:
            conn.request("POST", "/" + batch, body, {"Authorization": "Bearer " + token})
            if conn.getresponse().status == 204:
                return True
        except (OSError, HTTPException):
            pass
        finally:
            conn.close()
    print("Direct upload unavailable. Retaining result.json for collection.", flush=True)
    return False


def run(root, key, case):
    # Remain in SLAIM's process group so cancellation kills the children.
    binary, env = pool_worker.prepare(root, SimpleNamespace(series=case["series"]),
                                      case["sample"], case, time.monotonic() + 3600)
    with TemporaryDirectory(dir=root) as tmp:
        start = time.monotonic()
        result = workflow.run_case(binary, case, Path(tmp)/"output", case["budget"], env=env,
                                   recover_prefix=False, device=case["device"], raise_on_interrupt=True)
        return {"run": key, "series": case["series"], "index": case["index"],
                "seconds": time.monotonic()-start, "result": result}


def execute(root, key, batch, cases, target, output):
    token = os.environ.pop("SLAIM_JOB_TOKEN", "")
    url = os.environ.pop("UPLOAD_URL", "")
    cert = os.environ.pop("UPLOAD_CERT", "")
    start = time.monotonic()
    rows = []
    # Keep the last complete prefix if a subprocess is killed. A batch target
    # is a stop-between-cases hint, never a timeout for the current simulation.
    try:
        for case in cases:
            rows.append(run(root, key, case))
            body = json.dumps({"batch": batch, "rows": rows}, allow_nan=False,
                              separators=(",", ":")).encode()
            tmp = output.with_suffix(".tmp")
            tmp.write_bytes(body)
            tmp.replace(output)
            if time.monotonic()-start >= target or len(body) >= 32 * 1024 * 1024:
                break
    finally:
        if url and output.is_file():
            upload(url, cert, token, batch, output.read_bytes())


if __name__ == "__main__":
    _, key, batch, target = sys.argv
    cases = json.loads(zlib.decompress(base64.b64decode(os.environ.pop("MGPUSIM_BATCH"))))
    execute(Path.cwd(), key, batch, cases, int(target), Path("../result.json"))
