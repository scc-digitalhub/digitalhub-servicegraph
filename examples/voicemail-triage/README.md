<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Voicemails routed to the right desk, in any language

A municipality's contact centre receives voicemails in several languages. For each recording the graph writes down what was said, in the caller's language and in English. A chat model then fills in a form: what the message is about, how urgent it is, the number to call back, a summary. An urgent message goes to the on-call channel at once, and the others to the ticket queue. The caller of the graph, the voicemail system, gets the whole record.

```
recording ──▶ ensemble ─┬─ transcription (its language) ─┐  chat model, JSON schema   switch ── high ──▶ on-call
                        └─ translation (English) ────────┘  topic, urgency, callback,        └─ else ──▶ tickets
                                                            summary                     ──▶ the record, as the reply
```

What it shows:

- **The `translation` operation** of the [OpenAI node](../../README.md#openai-node) (Whisper translates any language to English), next to `transcription`, in an **ensemble**: both calls on the same recording at once.
- **Model output is data**: the chat model answers under a JSON schema with a closed set of topics and urgencies, and the switch routes on `urgency`, never on free text.
- **A record built across nodes**: the transcript is kept as a named part, the form is merged into it, and each branch of the switch says where it sent the record.

Inspired by the Audio Scribe feature of the Google AI Edge Gallery.

## Set up

From this folder:

```sh
docker compose up -d
curl -X POST http://localhost:8000/v1/models/Systran/faster-whisper-small
```

`docker compose up -d` starts [Speaches](https://speaches.ai) (port 8000), which serves speech recognition and translation through the OpenAI API, and the receiver of [ppe-compliance](../ppe-compliance/) (port 8095), which stands in for the on-call channel and the ticket queue. The `POST` downloads Whisper small into Speaches (about 0.5 GB) and answers when it is done.

The chat model (`gemma3`) comes from [Ollama](https://ollama.com) on this machine. Without Ollama installed, `docker compose --profile ollama up -d` also runs it in a container and downloads the model (3.3 GB).

| Variable | Default | |
|---|---|---|
| `SPEECH_BASE_URL` | `http://localhost:8000/v1` | Speaches; or a `vllmserve-speech` or `kubeai-speech` service on DigitalHub |
| `STT_MODEL` | `Systran/faster-whisper-small` | |
| `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `CHAT_MODEL` | Ollama on this machine, `gemma3` | |

## Run

From the repository root:

```sh
./servicegraph examples/voicemail-triage/pipeline.yaml
curl --data-binary @examples/voicemail-triage/tree-down.mp3 -H 'Content-Type: audio/mpeg' http://localhost:8080/
```

[`tree-down.mp3`](tree-down.mp3) is a message in Italian about a tree that has fallen across a street. The reply:

```json
{
  "language": "it",
  "original": "Buongiorno sono Giulia Bianchi, un albero è caduto in via Graziori e blocca la strada, per favore mandate qualcuno subito, il mio numero è 340-987-6543.",
  "english": "Good morning, I'm Giulia Bianchi. A tree fell through Grazoli and blocks the road. Please send someone immediately. My number is 340 987 6543.",
  "summary": "A tree has fallen onto the road, blocking traffic.",
  "topic": "roads",
  "reason": "Ms. Bianchi reports a tree has fallen onto the road, blocking traffic and requires immediate attention due to the potential hazard.",
  "urgency": "high",
  "callback_number": "3409876543",
  "sent_to": "on-call"
}
```

The same record reaches the receiver at `/on-call` (`docker compose logs -f receiver`, or http://localhost:8095/alerts).

Run on 17 December 2026 on an Apple M4 Pro: Speaches (`latest-cpu`) in Podman 5.8, Ollama 0.20.4 with `gemma3` on the machine, all on the CPU.

| Recording | Language | Topic | Urgency | Sent to | Time |
|---|---|---|---|---|---|
| [`tree-down.mp3`](tree-down.mp3): a fallen tree blocks a street | it | roads | high | on-call | 10.3 s |
| [`office-hours.mp3`](office-hours.mp3): the opening hours of the registry office, to renew an identity card | en | documents_and_offices | normal | tickets | 11.0 s |
| [`../asr/go2rtc/male_0_kmh.mp3`](../asr/go2rtc/male_0_kmh.mp3): a fable read in German, which asks nothing | de | other | low | tickets | 20.9 s |

Whisper takes most of the time: about 10 s per call for these recordings on the CPU, the two calls at once. The chat model takes about 2 s.

The two voicemails were made with the `speech` operation of Speaches (Kokoro, Apache-2.0; voices `if_sara` and `am_michael`), so the recordings in the repository have a known licence. Note what Whisper made of them: "via Grazioli" became "via Graziori" in the transcript and "Grazoli" in the translation. Names of streets are where speech recognition errs most, which matters when the record sends a crew.

## What the prompt needed

The first version of the system message listed the topics by name only and asked for "why the urgency you give is right". `gemma3` (4B) then wrote just `"high"` or `"normal"` as the reason, and filed the identity card question under `other`. Describing each topic in a few words, and asking for "one full sentence" as the reason, fixed both. The schema puts `summary` and `reason` before `urgency`, so the model writes what the message is about before it decides. A small model decides better that way (see "Model output is data" in the [README of the OpenAI node](../../README.md#openai-node)).

One instruction is still not always followed: `callback_number` should be digits only, and the model wrote `0461-555-210` for the English message. A transform node after `classify` can clean it with an expression.

## Things to try

- **More languages**: Whisper recognizes about a hundred. Record a message, or make one with Speaches' `speech` operation, and post it.
- **The on-call channel**: point the `on-call` node at a chat webhook or a paging service, with an `input_expr` that gives the summary and the number.
- **Transcription only**: for messages known to be in English, drop the `translate` branch and the ensemble; the record's `english` is then the transcript.

## Ports

8080 (the graph), 8000 (Speaches), 8095 (the receiver), 11434 (Ollama), 8090 (health). If 8000 is taken, change the left-hand side of its mapping in `docker-compose.yml` and set `SPEECH_BASE_URL=http://localhost:<port>/v1`.

## Clean up

```sh
docker compose down
docker compose down -v   # also delete the downloaded Whisper model
```
