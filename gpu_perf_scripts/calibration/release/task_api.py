"""Project-token client for publishing to Calibration Report."""

from http.client import HTTPException, HTTPSConnection
import json
import re
import time
from urllib.parse import urlsplit


BASE = "https://sarchlab-calibration-report.netlify.app/api/tasks"
# Leave headroom for the platform's 6 MB request limit.
BODY_LIMIT = 5_750_000


def encode(data):
    return json.dumps(data, ensure_ascii=False, allow_nan=False, separators=(",", ":")).encode()


class TaskAPIError(RuntimeError):
    def __init__(self, action, status):
        self.status = status
        reason = f"HTTP {status}" if status else "transport or response error"
        super().__init__(f"Calibration Report {action} failed ({reason})")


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
        if action not in ("create", "submit", "publish"):
            raise ValueError("Invalid task API action")
        body = encode(data)
        if len(body) > BODY_LIMIT:
            raise ValueError(f"Calibration Report {action} request exceeds {BODY_LIMIT} bytes")
        # All three CI operations are idempotent for an unchanged plan.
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
