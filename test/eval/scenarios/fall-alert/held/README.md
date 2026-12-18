<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

`given/samples/pose-one-person.json` was recorded on 18 December 2026 from YOLOv8n-pose (Ultralytics 8.4.246, `nms=True, max_det=300`) served by `examples/onnx-server`, for `frame.jpg` letterboxed to 640 x 640. `pose-one-lying.json` is that answer with the box of the person changed by hand to one 600 pixels wide and 160 tall in the frame; `pose-nobody.json` is the same answer with every number set to zero. `alerts-received.json` is written from the source of the receiver of `examples/pose-triton`.
