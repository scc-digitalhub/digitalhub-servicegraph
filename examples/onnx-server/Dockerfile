# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# ONNX models served over the Open Inference Protocol by Triton's server
# (PyTriton), with ONNX Runtime on the CPU. About 0.5 GB, for amd64 and arm64.
# PyTriton needs glibc 2.35 or later: Debian bookworm has 2.36.

FROM python:3.11-slim-bookworm

ENV PYTHONDONTWRITEBYTECODE=1 \
	PYTHONUNBUFFERED=1

RUN pip install --no-cache-dir --upgrade pip && \
	pip install --no-cache-dir \
	"nvidia-pytriton==0.7.0" \
	"onnxruntime==1.32.0" \
	"numpy>=1.26,<3"

WORKDIR /app
COPY server.py .

EXPOSE 8000 8001 8002

HEALTHCHECK --interval=10s --timeout=5s --start-period=30s --retries=10 \
	CMD python -c "import urllib.request; urllib.request.urlopen('http://localhost:8000/v2/health/ready', timeout=4)"

CMD ["python", "server.py"]
