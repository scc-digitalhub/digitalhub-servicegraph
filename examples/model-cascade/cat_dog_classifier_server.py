#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
Is it a cat or a dog? An HTTP service in the place of the first model of
KServe's image pipeline.

It runs an ImageNet classifier (Ultralytics YOLOv8n-cls) and adds up the
probabilities of the 118 dog breeds (classes 151 to 268) and of the five
domestic cats (281 to 285) of ImageNet.

Endpoints:
- GET /health
- POST /predict, with a picture (JPEG or PNG) as the body. The answer has the
  form of KServe's, with "dog", "cat" or "other" as the prediction:

  {"predictions": ["dog"], "scores": {"dog": 0.93, "cat": 0.01},
   "imagenet": {"class": "golden_retriever", "score": 0.41}}
"""

import logging
import os
from io import BytesIO

from flask import Flask, jsonify, request
from PIL import Image
from ultralytics import YOLO

logging.basicConfig(level=logging.INFO)
logger = logging.getLogger(__name__)

app = Flask(__name__)
model = None

DOGS = range(151, 269)
CATS = range(281, 286)


def init_model():
    global model
    if model is None:
        name = os.getenv("CLASSIFIER_MODEL", "yolov8n-cls.pt")
        logger.info("Loading %s", name)
        model = YOLO(name)


@app.route("/health", methods=["GET"])
def health():
    return jsonify({"status": "healthy", "model_loaded": model is not None}), 200


@app.route("/predict", methods=["POST"])
def predict():
    init_model()
    if not request.data:
        return jsonify({"error": "no picture in the body"}), 400
    try:
        image = Image.open(BytesIO(request.data)).convert("RGB")
    except Exception as exc:
        return jsonify({"error": f"not a picture: {exc}"}), 400

    probs = model(image, verbose=False)[0].probs
    values = probs.data.tolist()
    dog = sum(values[i] for i in DOGS)
    cat = sum(values[i] for i in CATS)
    threshold = float(request.args.get("threshold", "0.5"))
    label = "dog" if dog >= threshold else "cat" if cat >= threshold else "other"
    return jsonify(
        {
            "predictions": [label],
            "scores": {"dog": round(dog, 4), "cat": round(cat, 4)},
            "imagenet": {"class": model.names[probs.top1], "score": round(float(probs.top1conf), 4)},
        }
    ), 200


def main():
    port = int(os.getenv("PORT", "8084"))
    init_model()
    app.run(host="0.0.0.0", port=port, debug=False)


if __name__ == "__main__":
    main()
