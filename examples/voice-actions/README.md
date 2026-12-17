<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Spoken commands to the devices of a home

A spoken request ("turn on the light in the kitchen") is transcribed. A chat model, given three functions, chooses one and its arguments, and the graph calls the device API for that function. Another call to the model says in one sentence what was done, and the sentence is spoken back.

```
recording ──▶ transcription ──▶ chat model with tools ──▶ switch ── set_light ──────▶ POST /lights
                                (one function call)              ├─ set_temperature ─▶ POST /thermostat
                                                                 ├─ get_status ──────▶ POST /status
                                                                 └─ none ─────────────▶ "no device can do that"
          ──▶ chat model: one sentence ──▶ speech ──▶ MP3, with X-Command, X-Action, X-Answer
```

What it shows:

- **Function calling, one round**: the OpenAI node sends `tools` and `tool_choice` as request parameters, and its `output_expr` reads the chosen function and parses its arguments (a JSON string in the OpenAI API) with `json.parse`.
- **Every action is a branch**: the graph cannot call anything but the three device endpoints, each a node you can see, count in the metrics and trace. A request the model cannot map to a function goes to the default branch.
- **Audio in, audio out**: `transcription`, two `chat` calls and `speech`, as in [voice-assistant](../voice-assistant/), with an action in the middle.

Why one round and not an agent: a loop in which the model calls functions until it decides it is done would hide the calls, their cost and their failures inside one node. Section B8 of [the scenario proposal](../../docs/design/example-scenarios.md#b8-agents-tool-loops-of-unknown-length) explains why that is left to an agent service the graph calls.

Inspired by "Mobile Actions" and "Tiny Garden" in the Google AI Edge Gallery, which turn natural language into function calls on the device.

## Set up

From this folder:

```sh
docker compose up -d
curl -X POST http://localhost:8000/v1/models/Systran/faster-whisper-small
curl -X POST http://localhost:8000/v1/models/speaches-ai/Kokoro-82M-v1.0-ONNX
```

`docker compose up -d` starts [Speaches](https://speaches.ai) (port 8000) and [`home.py`](home.py) (port 8097), a stand-in for a home automation API that keeps the state of the lights and thermostats of four rooms and of two doors (`GET /state` shows it all). The two `POST` requests download the speech models into Speaches (about 0.8 GB).

The chat model must support function calling. `gemma3` does not in Ollama, so the graph uses `qwen2.5:3b` (1.9 GB): `ollama pull qwen2.5:3b` with [Ollama](https://ollama.com) on this machine, or `docker compose --profile ollama up -d` to run Ollama in a container and pull it there.

| Variable | Default | |
|---|---|---|
| `TOOLS_MODEL` | `qwen2.5:3b` | Any model with function calling: `llama3.2`, `qwen3`, a hosted model |
| `SPEECH_BASE_URL`, `STT_MODEL`, `TTS_MODEL`, `TTS_VOICE` | Speaches on this machine, Whisper small, Kokoro, `bf_emma` | |
| `HOME_API` | `http://localhost:8097` | The device API |

## Run

From the repository root:

```sh
./servicegraph examples/voice-actions/pipeline.yaml
curl --data-binary @examples/voice-actions/light-kitchen.mp3 -H 'Content-Type: audio/mpeg' \
  -D - http://localhost:8080/ -o answer.mp3
```

```
X-Command: Turn on the light in the kitchen please.
X-Action: set_light {"on":true,"room":"kitchen"}
X-Answer: The kitchen light has been turned on.
```

`answer.mp3` says the answer. `curl http://localhost:8097/state` now shows the kitchen light on.

Run on 17 December 2026 on an Apple M4 Pro: Speaches in Podman 5.8, Ollama 0.20.4 with `qwen2.5:3b` on the machine, all on the CPU.

| Recording | Function chosen | Answer spoken | Time |
|---|---|---|---|
| [`light-kitchen.mp3`](light-kitchen.mp3): "Turn on the light in the kitchen, please." | `set_light {"room": "kitchen", "on": true}` | The kitchen light has been turned on. | 4.2 s |
| [`bedroom-21.mp3`](bedroom-21.mp3): "Set the bedroom to twenty one degrees." | `set_temperature {"room": "bedroom", "degrees": 21}` | The bedroom thermostat has been set to 21 degrees. | 3.3 s |
| [`garage.mp3`](garage.mp3): "Is the garage door open?" | `get_status {"device": "garage_door"}` | The garage door is currently open. | 2.9 s |
| "Tell me a joke." | none (the model answered with text) | Could not tell a joke as there are no available devices for entertainment. | 3.3 s |
| "Set the kitchen to thirty five degrees." | `set_temperature {"room": "kitchen", "degrees": 35}` | The request could not be done as 35.0 degrees is outside the allowed range of 10 to 28 degrees… | 4.3 s |

The three recordings in the repository were made with the `speech` operation of Speaches (Kokoro, Apache-2.0, voice `bf_emma`). The last two requests were made the same way for the run and are not in the repository.

The device API, not the model, decides what is allowed: the model passed 35 degrees on, the API refused it, and the answer said why. Validating arguments where the action happens is what keeps a model's mistake from becoming a device's.

## How the graph works

1. `transcribe` (OpenAI node, `transcription`, English): the text, kept as the part `command`.
2. `choose` (OpenAI node, `chat`): the three functions as `tools` with JSON Schema parameters, `tool_choice: required`. With `output: response` the node returns the API's document. Its `output_expr` takes the first tool call (`function.name`, and `function.arguments` parsed from its JSON string), or `none` when the model answered with text.
3. `keep-action` keeps the choice as a part; the switch `call` posts the arguments to the endpoint of the function, or, for `none`, writes the device's "no".
4. `confirm` (OpenAI node, `chat`, at most 60 tokens): one sentence from the request and the device's answer, kept as the part `answer`.
5. `speak` (OpenAI node, `speech`): the MP3. `headers` sets `X-Command`, `X-Action` and `X-Answer` after it, as a service node's result carries the headers of its service; the HTTP source returns them (`response_headers`).

## Things to try

- **More devices**: add a function to `tools` and a branch to the switch, and the endpoint to `home.py`. A function without a branch goes to the default branch.
- **A real API**: Home Assistant's REST API (`POST /api/services/light/turn_on` with `{"entity_id": "light.kitchen"}` and a bearer token) is one `input_expr` and one header away.
- **Another language**: drop `language: "en"` from `transcribe` and ask the confirming model to answer in the language of the request; pick a Kokoro voice of that language.

## Ports

8080 (the graph), 8000 (Speaches), 8097 (the home API), 11434 (Ollama), 8090 (health).

## Clean up

```sh
docker compose down
docker compose down -v   # also delete the downloaded speech models
```
