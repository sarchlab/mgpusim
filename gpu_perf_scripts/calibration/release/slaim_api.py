"""Small client for the SLAIM open-job API. Only the dispatcher has a personal token."""
import hashlib
from http.client import HTTPException
import json
import os
import subprocess
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *args):
        # Never forward a personal token to a different endpoint.
        return None


class Client:
    def __init__(self, url):
        target = urlsplit(url)
        if target.scheme != "https" and not (
                target.scheme == "http" and target.hostname in ("127.0.0.1", "localhost", "::1")):
            raise ValueError("Use HTTPS for SLAIM")
        self.base = url.rstrip("/") + "/api/"
        self.token = os.environ.get("SLAIM_TOKEN", "").strip()
        if not self.token:
            raise ValueError("Set SLAIM_TOKEN on the dispatcher")
        self.http = build_opener(NoRedirect())

    def request(self, path, data=None, *, retry=True):
        upload = isinstance(data, bytes)
        body = data if upload or data is None else json.dumps(data, allow_nan=False).encode()
        headers = {"Authorization": "Bearer " + self.token,
                   "Content-Type": "application/octet-stream" if upload else "application/json"}
        req = Request(self.base + path, body, headers, method="PUT" if upload else None)
        for delay in (1, 3, 0):
            try:
                with self.http.open(req, timeout=60) as response:
                    # Task files originate on compute nodes. Bound the download.
                    raw = response.read(64 * 1024 * 1024 + 1)
                    if len(raw) > 64 * 1024 * 1024:
                        raise ValueError("Oversized SLAIM response")
                    return json.loads(raw)
            except (OSError, HTTPException) as exc:
                if isinstance(exc, HTTPError):
                    exc.close()
                    if not retry or not delay or (exc.code < 500 and exc.code != 429):
                        raise
                elif not retry or not delay:
                    # Normalize read timeouts and broken connections without
                    # making the dispatcher swallow database or file errors.
                    raise URLError(exc) from exc
                time.sleep(delay)

    def start(self, key, revision, args):
        # Include embedded kernels and fixtures, omit old extensionless sample executables.
        archive = subprocess.check_output([
            "git", "archive", "--format=tar.gz", revision, "go.mod", "go.sum", "internal",
            "amd/*.*", "gpu_perf_scripts/calibration",
        ])
        digest = hashlib.sha256(archive).hexdigest()
        job = self.request("jobs", {
            "name": key, "open": True, "hold": True, "priority": args.priority,
            "constraints": {"os": "linux", "labels": [args.label]},
            "resources": {"cores": args.cores, "memoryMb": args.memory_mb, "diskMb": args.disk_mb},
        }, retry=False)
        path = f"jobs/{job['id']}"
        print(f"SLAIM job {job['id']} for {key} at {revision}", flush=True)
        try:
            self.request(path + "/inputs/source.tar.gz", archive)
            self.request(path + "/start", {})
        except BaseException:
            self.request(path + "/cancel", {})
            raise
        return path, digest

    def tasks(self, path, indices):
        # A long task can remain active while thousands of later tasks finish.
        # Fetch only the pages containing an outstanding index.
        found = {}
        remaining = sorted(indices)
        while remaining:
            start = remaining[0]
            page = [i for i in remaining if i < start + 256]
            rows = self.request(f"{path}/tasks?offset={start}&limit={page[-1]-start+1}")
            for row in rows:
                if row["idx"] in indices:
                    found[row["idx"]] = row
            remaining = remaining[len(page):]
        if found.keys() != indices.keys():
            raise RuntimeError("SLAIM task list is incomplete")
        return found
