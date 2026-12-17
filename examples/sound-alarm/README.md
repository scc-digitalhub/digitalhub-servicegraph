<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Alarms and sirens, heard on a microphone

A microphone in a building, a warehouse or a street is listened to by a sound classifier. Every second, the last two seconds of audio go to [YAMNet](https://github.com/tensorflow/models/tree/master/research/audioset/yamnet), Google's classifier of 521 sounds. When one of the watched sounds is heard (a smoke alarm, a siren, a scream, breaking glass, a gunshot), the graph posts an alert. Every second's report goes to the terminal.

```
RTSP audio ──▶ media: resample 16 kHz, f32 mono, to_tensor ──▶ openinference (yamnet) ──▶ output_expr: the watched sounds
(every 1 s,    [samples] FP32, -1 to 1                         [frames, 521]                     │
 the last 2 s)                                       terminal ◀── report ◀── switch ── heard ──▶ POST alert
```

What it shows:

- **Audio to a model as a tensor**: the RTSP source gives an audio buffer, and the media node makes it the waveform YAMNet takes (16 kHz, mono, 32-bit floats from -1 to 1), with no preprocessing service. YAMNet computes its spectrogram inside the model.
- **A rolling window from the RTSP source**: `audio_chunk_size` with `audio_processing_interval` sends the last two seconds every second, so a short sound is heard whole in at least one window.
- **Picking classes out of a model's scores in an expression**: of the 521 scores of each 0.96 s frame, the expression keeps those of 14 watched sounds, each at its highest over the frames.

Inspired by the MediaPipe audio classifier samples, which run the same model.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` makes what is not kept in the repository:

- `models/yamnet.onnx`: YAMNet (Apache-2.0) [as converted to ONNX](https://huggingface.co/audiomagic/yamnet-onnx) with its spectrogram front end inside, pinned to a revision and checked against its SHA-256 (16 MB), with `yamnet_class_map.csv`, the names of the 521 classes.
- `go2rtc/siren.ogg`: [a fire engine's siren](https://commons.wikimedia.org/wiki/File:WWS_Fireenginesiren.ogg), recorded by Konrad Gutkowski for Work With Sounds (CC BY 4.0).
- `go2rtc/scene.wav`: 32 seconds at 16 kHz: speech (the recording of the [asr](../asr/) example, 10 s), a smoke alarm (beeps at 3.1 kHz, half a second every second, made by FFmpeg, 8 s), silence (2 s) and the siren (12 s).

`docker compose up -d` starts:

| Service | Port | What it is |
|---|---|---|
| `go2rtc` | 8554 (RTSP), 1985 (web) | Plays `scene.wav` in a loop as the audio stream `scene`, 16-bit linear PCM at 16 kHz |
| `onnx-server` | 8001 (gRPC), 8000 (HTTP) | Serves `models/yamnet.onnx` as the model `yamnet`; built from [`../onnx-server`](../onnx-server/) the first time (about 0.6 GB) |
| `receiver` | 8095 | The alert receiver of [ppe-compliance](../ppe-compliance/): prints the alerts and lists them at `GET /alerts` |

## Run

From the repository root:

```sh
./servicegraph examples/sound-alarm/pipeline.yaml
```

One report a second, on the terminal. During the speech:

```json
{"heard": [], "speech": 0.9999, "music": 0.0001, "silence": 0.0001}
```

During the smoke alarm, and during the siren:

```json
{"heard": [{"sound": "Alarm", "score": 0.875}, {"sound": "Smoke detector, smoke alarm", "score": 0.787}], "speech": 0.002, "music": 0.001, "silence": 0.008}
{"heard": [{"sound": "Fire alarm", "score": 0.951}, {"sound": "Alarm", "score": 0.934}], "speech": 0.006, "music": 0.059, "silence": 0.001}
```

A report that hears something is also posted to the receiver (`docker compose logs -f receiver`, or http://localhost:8095/alerts) as `{"microphone": "scene", "heard": [...]}`.

Run on 17 December 2026 on an Apple M4 Pro, with the services in Podman 5.8 (linux/arm64, CPU only). In 38 seconds, 38 windows of two seconds went through the model, in 25 ms each on average; 14 raised an alert. None came from the speech. The smoke alarm was heard in 8 of the 9 windows that covered it, as "Smoke detector, smoke alarm" and "Alarm". The siren was heard in about half of its 12 seconds, as "Fire alarm" and "Alarm". The recording has pauses and horn blasts between the wails, which YAMNet hears as "Vehicle horn", not a watched sound. YAMNet never called this siren "Siren" or "Fire engine (siren)": choose the watched classes by listening to what the model says about your sounds, not by their names.

## How the graph works

1. The RTSP source keeps a rolling buffer of `audio_max_size` bytes (two seconds of 16-bit samples at 16 kHz) and, every `audio_processing_interval` (1 s), emits its last `audio_chunk_size` bytes: two seconds, overlapping the previous window by one.
2. `to-tensor`, a media node: `resample` to 16 kHz (nothing to do for this stream; a camera microphone at 8 or 48 kHz needs it), `pcm` to 32-bit floats in mono, `to_tensor` named `waveform`.
3. `classify`, an OpenInference node. The tensor goes to the model's input of the same name, and only `output_0` is asked for (the model also has an embedding and a spectrogram). Its `output_expr` reads the `[frames, 521]` scores: for each of 14 watched classes, the highest score over the frames; the watched classes scoring 0.5 or more are `heard`, highest first. Speech, music and silence are reported as context.
4. `keep-report` stores the report as a named part. A switch posts an alert when something is heard, and `report` puts the report back as the content of the event, for the terminal.

## Things to try

- **Other sounds**: the 521 classes are in `models/yamnet_class_map.csv`. Add a line to the list in the expression, with the class's number and a name (a dog barking is 70 and already watched; a doorbell is 349).
- **A camera's microphone**: `input.url=rtsp://<camera>/<path>`. G.711 audio at 8 kHz is expanded and resampled to 16 kHz by the graph.
- **A stricter threshold**: replace `0.5` in the expression; the scores of the run above show how far the sounds of the example are from it.

## Limitations

- **An alert for every window** in which the sound is heard: a smoke alarm that rings for a minute posts sixty. Alerting once per event needs state between events (B3 in [the scenario proposal](../../docs/design/example-scenarios.md#b3-debounced-alerts-and-cooldowns)).
- **One score per class and window**, with nothing about where in the two seconds the sound was.

## Ports

8554 and 1985 (go2rtc), 8000 and 8001 (the model server), 8095 (the receiver), 8090 (health). If 8001 is taken, change the left-hand side of its mapping in `docker-compose.yml` and start the graph with `classify.address=localhost:<port>`. [ppe-compliance](../ppe-compliance/), [pose-triton](../pose-triton/) and [frame-to-frame](../frame-to-frame/) use some of the same ports: run one at a time.

## Clean up

```sh
docker compose down
rm -rf models go2rtc/siren.ogg go2rtc/scene.wav
```
