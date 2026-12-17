<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Asking a vision model about pictures

Two graphs that send pictures to a vision model through its OpenAI-compatible API, with the [OpenAI node](../../README.md#openai-node):

- [`pipeline.yaml`](pipeline.yaml): a caller posts a picture and a question, and gets the answer back.
- [`pipeline-camera.yaml`](pipeline-camera.yaml): a video stream is watched; for one frame a second the model counts the people and describes the scene, in JSON that follows a schema.

Neither has code of its own. The picture becomes an image part of the chat message (a data URL) because the expression that gives it, `body`, is a picture.

```
picture ──▶ Service Graph ──POST /v1/chat/completions──▶ vision model
            openai node       {"messages": [{"role": "user", "content": [
                                {"type": "text", "text": "How many dogs..."},
                                {"type": "image_url", "image_url": {"url": "data:image/jpeg;base64,..."}}]}]}
```

## The model server

Any server of the OpenAI API with a vision model works: Ollama, vLLM, llama.cpp, a `vllmserve-text` or `kubeai-text` service on DigitalHub, or a hosted provider. The graphs read where it is from the environment:

| Variable | Default |
|---|---|
| `OPENAI_BASE_URL` | `http://localhost:11434/v1` (Ollama on this machine) |
| `OPENAI_API_KEY` | none (local servers need none) |
| `VISION_MODEL` | `gemma3` |

With [Ollama](https://ollama.com) installed: `ollama pull gemma3`. Without it, the Compose file of this folder runs Ollama in a container and downloads the model (about 3.3 GB) into it:

```sh
cd examples/vision-chat
docker compose up -d ollama pull-model
```

## Ask about a picture

From the repository root:

```sh
./servicegraph examples/vision-chat/pipeline.yaml
```

```sh
curl --data-binary @examples/label_replacement/dogs.jpg -H 'Content-Type: image/jpeg' \
  'http://localhost:8080/?q=How+many+dogs+are+there+and+what+are+they+doing'
```

The reply is the text of the answer. Without `q` the question is "Describe this picture in one sentence." Run on 17 December 2026 with `gemma3` (4B) in Ollama 0.20.4 on an Apple M4 Pro:

```
Based on the image, there are **four** dogs.

They are being walked by a person. It looks like they are going for a walk or a stroll outdoors.
```

```
A person is walking four dogs – a chocolate Labrador, a white and black Collie, a border collie, and a fluffy Papillon – along a grassy path on a bright day.
```

Each answer took 2 to 5 seconds. The node adds the token counts of the model to the result as headers (`X-OpenAI-Input-Tokens`, `X-OpenAI-Output-Tokens`); add them to the HTTP source's `response_headers` to return them to the caller.

## Watch a stream

The stream is the sample video of the [pipeline example](../pipeline/), served as MJPEG by go2rtc:

```sh
cd examples/vision-chat
docker compose up -d go2rtc
cd ../..
./servicegraph examples/vision-chat/pipeline-camera.yaml
```

What the graph does with a frame:

1. The source takes one frame out of 25 (`frame_interval`).
2. A [media node](../../README.md#media-node) reduces it to fit in 768×768: vision models scale pictures down anyway, and a smaller one costs less time and fewer tokens.
3. The OpenAI node sends it with a JSON schema (`response_format`) and reads the answer as JSON (`output: json`). An answer that is not JSON fails the event (502) instead of passing on as text. `output_expr` adds the number of the frame.
4. A queue of one event, which drops the oldest, sits in front of the model. The model is slower than the stream; with the queue it always works on a recent frame, and the frames it cannot handle are dropped and counted.

The answers appear on the terminal. Run on 17 December 2026 (same machine and model), for 75 seconds:

```
Event Body: {"description":"The image shows a bustling Venetian square with several people sitting at outdoor cafes and strolling along the paved street, framed by historic buildings and a church.","frame":"1","people":30}
Event Body: {"description":"The image shows a bustling square in a European city, with a large white church dominating the background and a diverse group of people enjoying the outdoor space.","frame":"26","people":45}
Event Body: {"description":"The image shows a lively Venetian square with several people sitting at outdoor cafes and strolling along the pavement, framed by historic buildings and a large tree.","frame":"76","people":25}
...
level=WARN msg="Queue is full: events dropped" node=look overflow=drop_oldest dropped_since_last_report=9
```

28 answers in 75 seconds, about one every 2.7 seconds; the frames in between were dropped by the queue, as the warnings say. The counts of people vary from frame to frame by more than the scene does: a 4B model estimates a crowd, it does not count it.

## Things to try

- **Another server.** `OPENAI_BASE_URL=http://localhost:8000/v1 VISION_MODEL=Qwen/Qwen2.5-VL-7B-Instruct ./servicegraph examples/vision-chat/pipeline.yaml` for a vLLM server; on DigitalHub, the port-forwarded address of a `vllmserve-text` service and its `model_name`. Or change one node only: `describe.model=moondream`.
- **A hosted provider.** `OPENAI_BASE_URL=https://api.openai.com/v1 OPENAI_API_KEY=... VISION_MODEL=gpt-4.1-mini`. The pictures then leave your machine.
- **Stream the answer.** `./servicegraph examples/vision-chat/pipeline.yaml describe.stream=true describe.timeout=30`: the node reads the answer as a stream and assembles it, and `timeout` is then the silence allowed between two pieces, not the whole answer. The reply is the same. Run on 17 December 2026 with the question "Describe each dog in one sentence": a reply of 117 tokens in 3.9 s, the first piece after 2.3 s (`servicegraph_openai_first_token_seconds` on http://localhost:8090/metrics), most of it spent reading the picture.
- **Less detail.** `image_detail: low` makes the OpenAI API read a picture at 512×512, for a fraction of the tokens. Servers that do not know the setting ignore it.

## Clean up

```sh
cd examples/vision-chat
docker compose down        # add -v to remove the downloaded model too
```
