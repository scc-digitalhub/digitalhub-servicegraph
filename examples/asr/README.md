<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Speech recognition on an RTSP audio stream

This example transcribes a live audio stream. Service Graph reads audio from an RTSP server, and every two seconds sends what it has collected to a [Whisper](https://github.com/openai/whisper) speech-recognition service; the transcriptions are printed on the terminal.

It shows the RTSP source in audio mode and an HTTP service node working on raw audio.

## How it works

```
go2rtc (RTSP server)  ──audio──▶  Service Graph  ──POST /transcribe──▶  Whisper service
plays male_0_kmh.mp3              rtsp source                            (model "tiny")
as 16 kHz PCM                     every 2 s: all audio so far                  │
                                                                               ▼
                                  stdout  ◀──────────── transcription (JSON) ──┘
```

- **go2rtc** plays the recording [`go2rtc/male_0_kmh.mp3`](go2rtc/male_0_kmh.mp3) (37 seconds of German speech: the fable of the north wind and the sun) as the RTSP stream `mystream`, converted to 16 kHz, 16-bit mono PCM.
- **Service Graph** ([`pipeline_http.yaml`](pipeline_http.yaml)) collects the audio in a rolling buffer. Every `audio_processing_interval` (2000 ms) it sends the whole buffer (`audio_chunk_size: 0`) to the Whisper service. The buffer holds at most 1 MB, which is about 32 seconds of this audio; after that the oldest audio is discarded.
- **The Whisper service** ([`whisper_server.py`](whisper_server.py)) transcribes the PCM it receives with the `tiny` model and answers with JSON.

## Run it

1. Start the RTSP server and the Whisper service, from this folder:

   ```sh
   cd examples/asr
   docker compose up --build -d
   ```

   The first build downloads PyTorch and Whisper (the image is about 1 GB); when the service starts it downloads the `tiny` model. Wait until the service answers:

   ```sh
   curl http://localhost:8081/health
   # {"status": "ok", "model": "tiny"}
   ```

2. From the repository root, run the pipeline (see [Building Service Graph](../README.md#building-service-graph)):

   ```sh
   ./servicegraph examples/asr/pipeline_http.yaml
   ```

   The pipeline connects to `localhost` by default. It reads the host names from the environment variables `GO2RTC_HOST` and `ASR_HOST`, so the same file works inside the Compose network (see the commented `servicegraph` service in [`docker-compose.yml`](docker-compose.yml)).

## What to expect

Service Graph logs that it connected and found an LPCM track:

```
level=INFO msg="LPCM audio track set up" source.name=rtsp bit_depth=16 channels=1 sample_rate=16000
level=INFO msg="RTSP audio play started" source.name=rtsp
```

Then, about every two seconds, a transcription. Each one covers all the audio received so far, so it grows as the recording plays:

```
Event Status: 200
Event Body: transcription: "{\"transcription\": \" Eins stürten sich Nord, fint uns an.\", \"size\": 63680, \"test\": 37}"
Event Status: 200
Event Body: transcription: "{\"transcription\": \" 1. Stürten sich Nordwind und Sonne. Wer von Ihnen beiden Wollerstärke.\", \"size\": 128000, \"test\": 71}"
...
Event Body: transcription: "{\"transcription\": \" Eins stritten sich Nordwind und Sonne, wir von ihnen beiden Woller stärkerer wäre. Als ein Wanderer, der in ein warm Mantel gehüllt, war das wiegister herkommen. ...\", \"size\": 511680, ...}"
```

- `transcription` is the recognised text (non-ASCII characters appear escaped, as `ü`, in the raw output). The `tiny` model is fast but makes mistakes; the exact wording varies from run to run.
- `size` is the number of audio bytes transcribed: 32 000 bytes per second of audio, so it grows by about 64 000 per event until the buffer is full.

## Things to try

- **Transcribe only the latest audio.** Set `audio_chunk_size` to a number of bytes, for example 64000 for the last two seconds:

  ```sh
  ./servicegraph examples/asr/pipeline_http.yaml input.audio_chunk_size=64000
  ```

- **Telephone-quality audio, and only when someone speaks.** Many cameras and all telephone lines carry G.711 audio at 8 kHz, and Whisper takes 16 kHz. `pipeline_media.yaml` reads the same recording from the `telephone` stream, which has that format, and puts a [media node](../../README.md#media-node) in front of the service: it resamples every five-second chunk to 16 kHz and drops the chunks without speech.

  ```sh
  ./servicegraph examples/asr/pipeline_media.yaml
  ```

  The transcription arrives as before, five seconds at a time. With the `silence` stream nothing is printed, and the service is not called at all:

  ```sh
  STREAM=silence ./servicegraph examples/asr/pipeline_media.yaml
  ```

- **Send results elsewhere.** Replace the `stdout` output with a `webhook` or `file` sink (see the main [README](../../README.md#sinks)).
- **Use your own audio.** Put a file next to `male_0_kmh.mp3` and change the stream in [`go2rtc/go2rtc.yaml`](go2rtc/go2rtc.yaml), or point `input.url` at any RTSP server that offers LPCM or G.711 audio.

- **A standard server instead of `whisper_server.py`.** `pipeline_openai.yaml` is `pipeline_media.yaml` with its last node replaced by an [OpenAI node](../../README.md#openai-node): every chunk is uploaded, as a WAV file, to `/v1/audio/transcriptions` of any server of the OpenAI API. [Speaches](https://speaches.ai) serves it with faster-whisper, on a CPU:

  ```sh
  docker run -d --name speaches -p 8000:8000 ghcr.io/speaches-ai/speaches:latest-cpu
  curl -X POST http://localhost:8000/v1/models/Systran/faster-whisper-small   # downloads the model
  ./servicegraph examples/asr/pipeline_openai.yaml
  ```

  Run on 17 December 2026 with the `telephone` stream (Apple M4 Pro, CPU), the first chunks:

  ```
  Event Body: {"transcription":"Eins, dritten, sich Nord, Wind und Sonne. Wer von ihnen beiden wohl der stärkere wäre?"}
  Event Body: {"transcription":"ein Wanderer, der in einen warmen Mantel gehüllt war, des Weges daher kamen."}
  Event Body: {"transcription":"wurden einig, dass derjenige für den Stärkeren gelten sollte, der den Wanderer zwingen wird."}
  ```

  Words that fall on the edge of two chunks are cut, as they are with any fixed chunks. On DigitalHub, a `vllmserve-speech` or `kubeai-speech` service serves the same API: `ASR_BASE_URL=<its address>/v1 ASR_MODEL=<its model_name>`.

## Stop and clean up

Press Ctrl-C in Service Graph's terminal, then, in this folder:

```sh
docker compose down
```

## Troubleshooting

- **`connection refused` on port 8554.** The RTSP server is not running: check `docker compose ps`. The go2rtc web interface is at http://localhost:1985 and lists the stream `mystream`.
- **Port 8081 is already in use.** Change the mapping of the `asr` service in `docker-compose.yml` (for example `"18081:8081"`) and run the pipeline with `asr-service.url=http://localhost:18081/transcribe`.
- **Service Graph keeps logging "RTSP stream error, reconnecting".** The stream cannot be reached or offers no supported audio format. It retries for ever by default; set `max_retries` in the input to give up (and exit with an error) after that many attempts.
