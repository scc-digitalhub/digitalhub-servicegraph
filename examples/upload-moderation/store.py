#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
A stand-in for an object store: it keeps the pictures it is sent, and serves
them back.

- POST /: the body is stored under the event's ID (the X-Event-Id header
  Service Graph sends with every call), with an extension from the content
  type (.jpg, .png, .json). The answer is {"url": ...}.
- GET /files/<name>: the stored file.
- GET /health: 200.

Only the Python standard library is used.
"""

import json
import os
import re
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

DATA = Path(os.getenv("DATA_DIR", "/data"))
PUBLIC = os.getenv("PUBLIC_URL", "http://localhost:8098")
EXTENSIONS = {"image/jpeg": ".jpg", "image/png": ".png", "application/json": ".json"}


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        data = self.rfile.read(length)
        event_id = re.sub(r"[^A-Za-z0-9_-]", "_", self.headers.get("X-Event-Id") or "upload")
        name = event_id + EXTENSIONS.get(self.headers.get("Content-Type", ""), ".bin")
        (DATA / name).write_bytes(data)
        print(f"Stored {name}, {len(data)} bytes", flush=True)
        self._json(200, {"url": f"{PUBLIC}/files/{name}", "bytes": len(data)})

    def do_GET(self):
        if self.path == "/health":
            self._json(200, {"status": "healthy"})
            return
        name = self.path.removeprefix("/files/")
        path = DATA / name
        if not self.path.startswith("/files/") or "/" in name or not path.is_file():
            self._json(404, {"error": "not found"})
            return
        data = path.read_bytes()
        self.send_response(200)
        types = {".jpg": "image/jpeg", ".png": "image/png", ".json": "application/json"}
        self.send_header("Content-Type", types.get(path.suffix, "application/octet-stream"))
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _json(self, status, document):
        data = json.dumps(document).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


def main():
    DATA.mkdir(parents=True, exist_ok=True)
    port = int(os.getenv("PORT", "8098"))
    print(f"Storing in {DATA}, on http://0.0.0.0:{port}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
