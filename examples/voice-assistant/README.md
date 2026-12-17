<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# A voice assistant

[`pipeline.yaml`](pipeline.yaml) takes a spoken question and answers with speech. It chains three operations of the OpenAI API with the [OpenAI node](../../README.md#openai-node), and has no code:

```
question.wav ──▶ listen (transcription) ──▶ think (chat) ──▶ speak (speech) ──▶ answer.mp3
                  Whisper                    gemma3           Kokoro
```

- **listen** uploads the recording as a file (`multipart/form-data`) to `/v1/audio/transcriptions` and keeps the text of the answer.
- **think** sends the text to a chat model, with a system message that says what the assistant knows (the opening hours of a library) and how to answer (short, spoken sentences, no formatting).
- **speak** sends the answer to `/v1/audio/speech`; its result, an MP3 file, is the reply.
- The text of the question and of the answer are kept as [named parts](../../README.md#images-audio-and-tensors) and returned as the headers `X-Question` and `X-Answer`.

## The services

| Variable | Default | |
|---|---|---|
| `SPEECH_BASE_URL` | `http://localhost:8000/v1` | [Speaches](https://speaches.ai): speech recognition and synthesis |
| `ASR_MODEL` | `Systran/faster-whisper-small` | |
| `TTS_MODEL`, `TTS_VOICE` | `speaches-ai/Kokoro-82M-v1.0-ONNX`, `af_heart` | |
| `OPENAI_BASE_URL` | `http://localhost:11434/v1` | Ollama on this machine |
| `CHAT_MODEL` | `gemma3` | |

```sh
cd examples/voice-assistant
docker compose up -d speaches          # and ollama pull-model, without Ollama on this machine
curl -X POST http://localhost:8000/v1/models/Systran/faster-whisper-small
curl -X POST http://localhost:8000/v1/models/speaches-ai/Kokoro-82M-v1.0-ONNX
```

The two `POST` requests download the models into Speaches (about 0.8 GB together); they answer when the download is done.

On DigitalHub, a `vllmserve-speech` or `kubeai-speech` service serves the transcription. Set `listen.base_url` to its address (after `dhcli port-forward`) and `ASR_MODEL` to its `model_name`.

## Run

From the repository root:

```sh
./servicegraph examples/voice-assistant/pipeline.yaml
```

```sh
curl --data-binary @examples/voice-assistant/question.wav -H 'Content-Type: audio/wav' \
  -D - -o answer.mp3 http://localhost:8080/
```

[`question.wav`](question.wav) asks "Hello! On which days is the library open, and until what time?". It was made with the speech operation of Speaches (Kokoro, voice `af_heart`). Any recording works: WAV, MP3, FLAC, Ogg, M4A or WebM, sent with its content type.

## What to expect

Run on 17 December 2026 (Speaches with faster-whisper small and Kokoro, Ollama 0.20.4 with `gemma3`, Apple M4 Pro, all on the CPU), 5.2 seconds:

```
HTTP/1.1 200 OK
Content-Type: audio/mp3
X-Answer: We’re open Monday through Saturday, from 9am to 7pm.  You can always find us there!
X-Question: Hello, on which days is the library open, and until what time?
```

`answer.mp3` says the answer, in Kokoro's voice. Transcribed back with the same Whisper model, it reads "We're open Monday through Saturday from 9 a.m. to 7 p.m. You can always find us there." The hours come from the system message.

The headers are set by the last node of the graph, after `speak`: the result of a service node carries the headers of its service, so headers set before it would not reach the reply.
