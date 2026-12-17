<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Asking a model about what it hears

[`pipeline.yaml`](pipeline.yaml) sends the audio of a stream to an audio-language model, inside a chat message, and asks about the sound itself: which language is spoken, and whether the speaker sounds calm or upset. A transcript would not tell either.

```
RTSP audio ──▶ speech (media: resample to 16 kHz, drop silence) ──▶ listen (chat with audio) ──▶ terminal
```

The [OpenAI node](../../README.md#openai-node) sees that the expression `body` gives an audio buffer, wraps it in a WAV file and sends it as an `input_audio` part of the message. The stream is the recording of the [asr example](../asr/) (German, as telephone-quality audio).

> **llama.cpp version.** The Compose file pins `llama.cpp:server-b12602`. Later builds (b13024 to at least b13409) abort on the first audio sent to Ultravox (`encode: expected output 188 tokens, got 187`). The container then exits, and the pipeline only logs `connection refused` on port 8082. Ollama, which the other examples use, does not take audio in chat messages (0.20.4 refuses an `input_audio` part as "image: unknown format").

## The server

The server must take audio in chat messages, which not every OpenAI-compatible server does:

| Server | |
|---|---|
| llama.cpp `llama-server` with an audio model (Ultravox, Qwen2.5-Omni, Voxtral) | The Compose file of this folder: Ultravox 0.5 (Llama 3.2 1B), downloaded on the first start (about 2 GB) |
| vLLM with an audio model | On DigitalHub, a `vllmserve-text` service with such a model |
| A hosted provider with audio input | `AUDIO_BASE_URL`, `AUDIO_API_KEY`, `AUDIO_MODEL` |

## Run

```sh
cd examples/audio-chat
docker compose up -d                 # (or podman compose) go2rtc and llama.cpp; wait until http://localhost:8082/health answers 200
cd ../..
./servicegraph examples/audio-chat/pipeline.yaml
```

Every five seconds of speech, the model's answer appears on the terminal. With `STREAM=silence` nothing is sent: the media node drops chunks without speech.
