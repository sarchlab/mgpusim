"""Project-token client for publishing to Calibration Report."""

import base64
from http.client import HTTPException, HTTPSConnection
import json
import os
import re
import time
from urllib.parse import urlsplit


SITE = "https://sarchlab-calibration-report.netlify.app"
BASE = SITE + "/api/tasks"
# Leave headroom for the platform's 6 MB request limit.
BODY_LIMIT = 5_750_000


def encode(data):
    return json.dumps(data, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode()


class TaskAPIError(RuntimeError):
    def __init__(self, action, status):
        self.status = status
        reason = f"HTTP {status}" if status else "transport or response error"
        super().__init__(f"Calibration Report {action} failed ({reason})")


def report_site():
    # This setting comes only from trusted repository configuration.
    origin = os.environ.get("CALIBRATION_REPORT_URL") or SITE
    if not re.fullmatch(r"https://[A-Za-z0-9.-]+(?::[0-9]{1,5})?/?", origin):
        raise ValueError("Expected an HTTPS Calibration Report origin")
    return origin.rstrip("/")


class TaskAPI:
    def __init__(self, token, base=BASE):
        self._url = urlsplit(base)
        if (self._url.scheme != "https" or not self._url.hostname or self._url.username is not None
                or self._url.query or self._url.fragment):
            raise ValueError("Expected an HTTPS task API base URL")
        if not token or not re.fullmatch(r"[!-~]+", token):
            raise ValueError("Missing or invalid Calibration Report token")
        self._token = token

    def post(self, action, data):
        if action not in ("create", "submit", "publish", "prepare-artifact", "complete-artifact"):
            raise ValueError("Invalid task API action")
        body = encode(data)
        if len(body) > BODY_LIMIT:
            raise ValueError(f"Calibration Report {action} request exceeds {BODY_LIMIT} bytes")
        # All supported CI operations are idempotent for an unchanged plan.
        for delay in (0, 2, 5, 15):
            if delay:
                time.sleep(delay)
            connection = HTTPSConnection(self._url.hostname, self._url.port, timeout=90)
            try:
                connection.request("POST", self._url.path.rstrip("/") + "/" + action, body,
                                   {"Authorization": "Bearer " + self._token, "Content-Type": "application/json"})
                response = connection.getresponse()
                status = response.status
                if 200 <= status < 300:
                    value = json.loads(response.read())
                    if isinstance(value, dict):
                        return value
                    status = None
                elif status not in (408, 429) and status < 500:
                    # Do not follow redirects or copy upstream error pages into CI logs.
                    break
            except (HTTPException, OSError, ValueError):
                status = None
            finally:
                connection.close()
        raise TaskAPIError(action, status)


def signed_put(grant, stream, size, digest):
    """Send exactly the checked grant headers. Never forward the project token."""
    headers = {
        "content-length": str(size), "if-none-match": "*",
        "x-amz-checksum-sha256": base64.b64encode(bytes.fromhex(digest)).decode(),
        "x-amz-sdk-checksum-algorithm": "SHA256",
    }
    if grant.get("headers") != headers or not isinstance(grant.get("url"), str):
        raise ValueError("Invalid signed artifact upload headers")
    try:
        url = urlsplit(grant["url"])
        if (url.scheme != "https" or not url.hostname or url.username is not None
                or url.fragment or not url.path):
            raise ValueError
        connection = HTTPSConnection(url.hostname, url.port, timeout=300)
    except (ValueError, HTTPException):
        raise ValueError("Expected an HTTPS upload URL") from None
    try:
        stream.seek(0)
        connection.request("PUT", url.path + ("?" + url.query if url.query else ""), stream, headers)
        return connection.getresponse().status
    except (OSError, HTTPException, ValueError):
        # The object may be complete despite a lost response. Do not print
        # an exception from the transport, which may include a signed URL.
        return None
    finally:
        connection.close()


def ensure_uploaded(api, name, stream, size, digest):
    """Reuse verified files or create conditionally, verifying ambiguous PUTs."""
    data = {"name": name, "bytes": size, "sha256": digest}
    for delay in (0, 2, 5):
        if delay:
            time.sleep(delay)
        grant = api.post("prepare-artifact", data)
        if grant.get("ready") is True:
            return
        if grant.get("ready") is not False:
            raise ValueError("Invalid artifact preparation response")
        status = signed_put(grant, stream, size, digest)
        if status is not None and not (200 <= status < 300 or status in (403, 408, 409, 412, 429) or status >= 500):
            raise TaskAPIError("artifact PUT", status)
        try:
            if api.post("complete-artifact", {"sha256": digest}).get("ready") is True:
                return
            raise ValueError("Invalid artifact completion response")
        except TaskAPIError as error:
            # A missing or mismatched object needs a fresh grant.
            if error.status != 409:
                raise
    raise TaskAPIError("complete-artifact", 409)
