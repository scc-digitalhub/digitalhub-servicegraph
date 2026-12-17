#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
Serves ONNX models over the Open Inference Protocol (KServe V2), with the
server of Triton.

Every *.onnx file in MODEL_DIR (default /models) is a model named after the
file: models/pose.onnx is the model "pose". Its inputs and outputs, with their
data types and shapes, are those the file declares; a dimension the file
leaves open is -1. ONNX Runtime runs the model on the CPU.

The server is Triton's, through PyTriton: gRPC on 8001, HTTP on 8000
(/v2/health/ready, /v2/models/<name>), metrics on 8002. A client sees what a
Triton Inference Server with the ONNX Runtime backend would show it, and a
graph written for one works with the other.

Requests are not batched: each request runs on its own, with the shapes it
gives.
"""

import logging
import os
from pathlib import Path

import numpy as np
import onnxruntime as ort
from pytriton.model_config import ModelConfig, Tensor
from pytriton.triton import Triton, TritonConfig

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
logger = logging.getLogger("onnx-server")

DTYPES = {
    "tensor(float)": np.float32,
    "tensor(float16)": np.float16,
    "tensor(double)": np.float64,
    "tensor(int64)": np.int64,
    "tensor(int32)": np.int32,
    "tensor(int16)": np.int16,
    "tensor(int8)": np.int8,
    "tensor(uint8)": np.uint8,
    "tensor(bool)": np.bool_,
}


def shape_of(arg):
    return tuple(d if isinstance(d, int) and d > 0 else -1 for d in arg.shape)


def tensors(args):
    out = []
    for arg in args:
        if arg.type not in DTYPES:
            raise ValueError(f"{arg.name}: data type {arg.type} is not supported")
        out.append(Tensor(name=arg.name, dtype=DTYPES[arg.type], shape=shape_of(arg)))
    return out


def make_infer(session, input_names, input_types):
    def infer(requests):
        replies = []
        for request in requests:
            feed = {name: np.asarray(request[name], dtype=input_types[name]) for name in input_names}
            outputs = session.run(None, feed)
            replies.append({out.name: value for out, value in zip(session.get_outputs(), outputs)})
        return replies

    return infer


def main():
    model_dir = Path(os.getenv("MODEL_DIR", "/models"))
    files = sorted(model_dir.glob("*.onnx"))
    if not files:
        raise SystemExit(f"No *.onnx file in {model_dir}")

    threads = int(os.getenv("ORT_THREADS", "0"))  # 0: ONNX Runtime decides
    options = ort.SessionOptions()
    options.intra_op_num_threads = threads

    config = TritonConfig(
        http_port=int(os.getenv("HTTP_PORT", "8000")),
        grpc_port=int(os.getenv("GRPC_PORT", "8001")),
        metrics_port=int(os.getenv("METRICS_PORT", "8002")),
    )
    with Triton(config=config) as triton:
        for path in files:
            session = ort.InferenceSession(str(path), options, providers=["CPUExecutionProvider"])
            inputs, outputs = session.get_inputs(), session.get_outputs()
            for arg in inputs:
                logger.info("%s: input %s %s %s", path.stem, arg.name, arg.type, shape_of(arg))
            for arg in outputs:
                logger.info("%s: output %s %s %s", path.stem, arg.name, arg.type, shape_of(arg))
            triton.bind(
                model_name=path.stem,
                infer_func=make_infer(
                    session,
                    [arg.name for arg in inputs],
                    {arg.name: DTYPES[arg.type] for arg in inputs},
                ),
                inputs=tensors(inputs),
                outputs=tensors(outputs),
                config=ModelConfig(batching=False),
                strict=True,
            )
        logger.info("Serving %s", ", ".join(p.stem for p in files))
        triton.serve()


if __name__ == "__main__":
    main()
