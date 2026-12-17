<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# ONNX models over the Open Inference Protocol

Not an example of its own: the model server that [pose-triton](../pose-triton/), [sound-alarm](../sound-alarm/) and [frame-to-frame](../frame-to-frame/) use. Their `docker-compose.yml` build it from this folder.

[`server.py`](server.py) serves every `*.onnx` file of a folder (`/models` in the container) over the Open Inference Protocol (KServe V2): gRPC on port 8001, HTTP on 8000. `models/pose.onnx` is the model `pose`. Its inputs and outputs are those the file declares, and a dimension the file leaves open is `-1`. ONNX Runtime runs the models on the CPU.

The server answering is Triton's own, through [PyTriton](https://github.com/triton-inference-server/pytriton), so a graph sees what a Triton Inference Server with the ONNX Runtime backend would show it:

```sh
curl http://localhost:8000/v2/models/mosaic
```

```json
{"name": "mosaic", "versions": ["1"], "platform": "python",
 "inputs": [{"name": "input1", "datatype": "FP32", "shape": [1, 3, 224, 224]}],
 "outputs": [{"name": "output1", "datatype": "FP32", "shape": [1, 3, 224, 224]}]}
```

## Why not Triton itself

The examples would run unchanged against Triton (`nvcr.io/nvidia/tritonserver:<version>-py3`) with a model repository holding the same `.onnx` files. Its image (26.11) is about 10 GB to download for either amd64 or arm64, and more once unpacked. That is too much for an example, and more than the virtual machine of Docker or Podman on a laptop often has free. This image is about 0.6 GB and builds for both architectures. On DigitalHub, a model served by KServe or Triton takes its place: only the address in the graph changes.

Two differences from Triton with the ONNX backend: the server reports `"platform": "python"` (PyTriton runs the models through Triton's Python backend), and requests are not batched together.

## Configuration

| Variable | Default | |
|---|---|---|
| `MODEL_DIR` | `/models` | The folder of the `.onnx` files |
| `GRPC_PORT`, `HTTP_PORT`, `METRICS_PORT` | 8001, 8000, 8002 | Triton's ports |
| `ORT_THREADS` | 0 | Threads per model for ONNX Runtime; 0 lets it choose |

When it starts, Triton logs `Failed to initialize NVML` and `DCGM unable to start`: it looks for a GPU and finds none, which is expected.
