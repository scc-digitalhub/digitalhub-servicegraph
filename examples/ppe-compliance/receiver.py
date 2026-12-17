#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
A stand-in for an alerting system: it accepts JSON documents and keeps them.

- POST <any path>: the document is printed on one line and kept (the last 100).
- GET /alerts: the documents kept, newest last.
- GET /health: 200.

Only the Python standard library is used.
"""

import json
import os
import time
from collections import deque
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

KEPT = deque(maxlen=int(os.getenv("KEEP", "100")))


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length)
        try:
            body = json.loads(raw)
        except ValueError:
            body = raw.decode("utf-8", "replace")
        entry = {
            "received": time.strftime("%Y-%m-%dT%H:%M:%S%z"),
            "path": self.path,
            "event_id": self.headers.get("X-Event-Id"),
            "body": body,
        }
        KEPT.append(entry)
        print(json.dumps(entry), flush=True)
        self._reply(200, {"received": True})

    def do_GET(self):
        if self.path == "/health":
            self._reply(200, {"status": "healthy"})
        elif self.path == "/alerts":
            self._reply(200, list(KEPT))
        else:
            self._reply(404, {"error": "not found"})

    def _reply(self, status, document):
        data = json.dumps(document).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


def main():
    port = int(os.getenv("PORT", "8095"))
    print(f"Receiving on http://0.0.0.0:{port}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
