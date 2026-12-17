# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Text in pictures: PaddleOCR's models run by RapidOCR with ONNX Runtime, on
# the CPU. The models come with the rapidocr_onnxruntime package (Apache-2.0).
# For amd64 and arm64.

FROM python:3.11-slim-bookworm

ENV PYTHONDONTWRITEBYTECODE=1 \
	PYTHONUNBUFFERED=1

# OpenCV, which RapidOCR uses, needs these libraries.
RUN apt-get update && apt-get install -y --no-install-recommends libgl1 libglib2.0-0 \
	&& rm -rf /var/lib/apt/lists/*

RUN pip install --no-cache-dir --upgrade pip && \
	pip install --no-cache-dir \
	"rapidocr_onnxruntime==1.4.4" \
	"flask==3.0.3"

WORKDIR /app
COPY server.py .

EXPOSE 8088

HEALTHCHECK --interval=10s --timeout=5s --start-period=20s --retries=10 \
	CMD python -c "import urllib.request; urllib.request.urlopen('http://localhost:8088/health', timeout=4)"

CMD ["python", "server.py"]
