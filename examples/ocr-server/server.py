#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
Reads the text of a picture: PaddleOCR's detection and recognition models,
run by RapidOCR with ONNX Runtime on the CPU.

Endpoints:
- GET /health
- POST /ocr, with a picture (JPEG or PNG) as the body. The answer:

  {"text": "all the lines, top to bottom, joined by line breaks",
   "lines": [{"text": "...", "score": 0.98, "box": [[x, y], [x, y], [x, y], [x, y]]}, ...]}

  Query parameter min_score (default 0.5): lines read with a lower
  confidence are left out.
"""

import logging
import os

import cv2
import numpy as np
from flask import Flask, jsonify, request
from rapidocr_onnxruntime import RapidOCR

logging.basicConfig(level=logging.INFO)
logger = logging.getLogger("ocr-server")

app = Flask(__name__)
engine = RapidOCR()


@app.route("/health", methods=["GET"])
def health():
    return jsonify({"status": "healthy"}), 200


@app.route("/ocr", methods=["POST"])
def ocr():
    if not request.data:
        return jsonify({"error": "no picture in the body"}), 400
    image = cv2.imdecode(np.frombuffer(request.data, np.uint8), cv2.IMREAD_COLOR)
    if image is None:
        return jsonify({"error": "the body is not a picture"}), 400
    min_score = float(request.args.get("min_score", "0.5"))

    result, _ = engine(image)
    lines = []
    for box, text, score in result or []:
        if float(score) < min_score:
            continue
        lines.append({"text": text, "score": round(float(score), 4),
                      "box": [[int(x), int(y)] for x, y in box]})
    # Top to bottom, then left to right.
    lines.sort(key=lambda l: (min(p[1] for p in l["box"]), min(p[0] for p in l["box"])))
    return jsonify({"text": "\n".join(l["text"] for l in lines), "lines": lines}), 200


def main():
    port = int(os.getenv("PORT", "8088"))
    app.run(host="0.0.0.0", port=port, debug=False)


if __name__ == "__main__":
    main()
