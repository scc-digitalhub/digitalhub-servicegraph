<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

The reference result of the scenario `voicemail-triage`.

Two services are **planned**, from the basic model catalog, and nothing runs yet. To deploy:

- `speech` (speech recognition): OpenAI Whisper small as faster-whisper, served by Speaches (`docker run -p 8000:8000 ghcr.io/speaches-ai/speaches:latest-cpu`).
- `chat` (text generation): gemma3, served by Ollama (`ollama pull gemma3`).

Once they run, confirm each against its descriptor and remove `status: planned`.
