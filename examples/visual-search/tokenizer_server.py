#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
Turns a text into the token numbers CLIP's text model takes, with the
tokenizer that comes with the model (tokenizer.json, Hugging Face's
tokenizers library).

- POST /tokenize, with {"text": "..."}: {"input_ids": [49406, ..., 49407]},
  at most 77 numbers, CLIP's limit.
- GET /health: 200.

The graph sends the numbers to the text model on the inference server.
Tokenizing cannot be done in an expression, and the OpenInference node does
not send text tensors (BYTES) yet, so it is a service.
"""

import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from tokenizers import Tokenizer

TOKENIZER = Tokenizer.from_file(os.getenv("TOKENIZER", "/models/tokenizer.json"))
TOKENIZER.enable_truncation(77)


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        try:
            text = json.loads(self.rfile.read(length))["text"]
        except (ValueError, KeyError, TypeError):
            self._reply(400, {"error": 'expected {"text": "..."}'})
            return
        self._reply(200, {"input_ids": TOKENIZER.encode(str(text)).ids})

    def do_GET(self):
        if self.path == "/health":
            self._reply(200, {"status": "healthy"})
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
    port = int(os.getenv("PORT", "8089"))
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
