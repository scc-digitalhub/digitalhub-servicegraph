#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
A stand-in for a model monitoring system: it receives one comparison per
request and keeps running totals.

- POST /compare: a comparison, as the graph sends it.
- GET /stats: the totals.
- GET /health: 200.

Only the Python standard library is used.
"""

import json
import os
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

LOCK = threading.Lock()
STATS = {
    "requests": 0,
    "compared": 0,            # both models answered
    "candidate_failed": 0,
    "production_failed": 0,   # the candidate's answer was served
    "mean_agreement": None,   # over the compared requests
    "disagreements": 0,       # compared requests with agreement below 1
    "only_production": {},    # labels found by production only, with counts
    "only_candidate": {},     # labels found by the candidate only, with counts
}
SUM = {"agreement": 0.0}


def record(doc):
    with LOCK:
        STATS["requests"] += 1
        failed = doc.get("failed") or []
        if "candidate" in failed:
            STATS["candidate_failed"] += 1
        if "production" in failed:
            STATS["production_failed"] += 1
        comparison = doc.get("comparison")
        if comparison:
            STATS["compared"] += 1
            SUM["agreement"] += comparison["agreement"]
            STATS["mean_agreement"] = round(SUM["agreement"] / STATS["compared"], 3)
            if comparison["agreement"] < 1:
                STATS["disagreements"] += 1
            for key in ("only_production", "only_candidate"):
                for label in comparison.get(key, []):
                    STATS[key][label] = STATS[key].get(label, 0) + 1


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        try:
            doc = json.loads(self.rfile.read(length))
        except ValueError:
            self._reply(400, {"error": "not JSON"})
            return
        record(doc)
        print(json.dumps(doc), flush=True)
        self._reply(200, {"recorded": True})

    def do_GET(self):
        if self.path == "/health":
            self._reply(200, {"status": "healthy"})
        elif self.path == "/stats":
            with LOCK:
                self._reply(200, STATS)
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
    port = int(os.getenv("PORT", "8096"))
    print(f"Monitoring on http://0.0.0.0:{port}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
