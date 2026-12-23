"""Optional, private result inbox. Only the dispatcher writes the database."""
from contextlib import contextmanager
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import ipaddress
import json
import os
import re
import ssl
from tempfile import NamedTemporaryFile
from threading import BoundedSemaphore, Lock, Thread
from urllib.parse import urlsplit

MAX_BYTES = 64 * 1024 * 1024


def identity(tasks):
    # This ID is public. Never put a lease or a credential in the job spec.
    return sha256(b"mgpusim batch " + b"".join(t.token.bytes for t in tasks)).hexdigest()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass  # Do not log request data.

    def do_POST(self):
        inbox = self.server.inbox
        batch = self.path.removeprefix("/")
        size = self.headers.get("Content-Length", "")
        if not size.isascii() or not size.isdigit() or len(size) > 8 or int(size) > MAX_BYTES:
            return self.send_error(413)
        if batch not in inbox.expected:
            return self.send_error(404)
        if not inbox.authorized(self.headers.get("Authorization", "")):
            return self.send_error(403)
        body = self.rfile.read(int(size))
        if len(body) != int(size):
            return self.send_error(400)
        try:
            result = json.loads(body)
            if result["batch"] != batch or not isinstance(result["rows"], list):
                return self.send_error(400)
        except (KeyError, TypeError, ValueError, RecursionError):
            return self.send_error(400)
        # Publish a complete file just once, even if the response gets lost.
        dest = inbox.file(batch)
        with NamedTemporaryFile(dir=dest.parent) as tmp:
            tmp.write(body)
            tmp.flush()
            with inbox.lock:
                if batch not in inbox.expected:
                    return self.send_error(404)
                if dest.exists():
                    if dest.read_bytes() != body:
                        return self.send_error(409)
                else:
                    os.link(tmp.name, dest)
        self.send_response(204)
        self.end_headers()


class Server(ThreadingHTTPServer):
    # Do the handshake inside a bounded worker thread, with a timeout.
    request_queue_size = 64

    def process_request(self, request, address):
        if not self.slots.acquire(blocking=False):
            return self.shutdown_request(request)
        super().process_request(request, address)

    def process_request_thread(self, request, address):
        try:
            request.settimeout(20)
            with self.tls.wrap_socket(request, server_side=True) as stream:
                self.finish_request(stream, address)
        except OSError:
            pass
        finally:
            self.slots.release()
            request.close()


class Inbox:
    def __init__(self, args, api):
        self.args = args
        self.api = api
        self.expected = set()
        self.lock = Lock()
        self.job = self.verified = self.certificate = None

    def authorized(self, header):
        # SLAIM job inputs are readable by other users. Never put a secret
        # there. Only accept SLAIM's injected, read-only token for this job.
        if not self.job or not re.fullmatch(r"Bearer slaim_job_[A-Za-z0-9_-]{32}", header):
            return False
        digest = sha256(header.encode()).digest()
        if self.verified is None and self.api.probe(self.job, header):
            self.verified = digest
        return self.verified == digest

    def file(self, batch):
        return self.args.state_dir / (batch + ".json")

    def forget(self, tasks):
        batch = identity(tasks)
        with self.lock:
            self.expected.discard(batch)
            self.file(batch).unlink(missing_ok=True)

    @contextmanager
    def listen(self):
        args = self.args
        if not any((args.upload_url, args.upload_cert, args.upload_key)):
            yield
            return
        if not all((args.upload_url, args.upload_cert, args.upload_key)):
            raise ValueError("Supply --upload-url, --upload-cert and --upload-key together")
        url = urlsplit(args.upload_url)
        ip = ipaddress.IPv4Address(url.hostname)
        if (url.scheme != "https" or not url.port or url.netloc != f"{ip}:{url.port}"
                or url.path or url.query or url.fragment or ip.is_unspecified or ip.is_multicast
                or not (ip.is_private or ip in ipaddress.ip_network("100.64.0.0/10"))):
            raise ValueError("Use a private HTTPS IPv4 address and port")
        # Validate a dedicated public certificate before opening any claims.
        pem = args.upload_cert.read_text().strip()
        if not re.fullmatch(r"-----BEGIN CERTIFICATE-----[a-zA-Z0-9+/=\s]+-----END CERTIFICATE-----", pem):
            raise ValueError("Use one public PEM certificate for --upload-cert")
        self.certificate = ssl.DER_cert_to_PEM_cert(ssl.PEM_cert_to_DER_cert(pem))
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(args.upload_cert, args.upload_key)
        with Server((str(ip), url.port), Handler) as server:
            server.inbox, server.tls = self, tls
            server.slots = BoundedSemaphore(args.collectors)
            thread = Thread(target=server.serve_forever, daemon=True)
            thread.start()
            try:
                yield
            finally:
                server.shutdown()
                thread.join()
