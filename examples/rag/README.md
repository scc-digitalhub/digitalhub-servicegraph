<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Answering questions from documents

Retrieval-augmented generation with two graphs, an embedding model, a chat model and a vector store, and no code:

- [`ingest.yaml`](ingest.yaml) embeds a batch of documents with one call and stores them in [Qdrant](https://qdrant.tech).
- [`ask.yaml`](ask.yaml) embeds a question, retrieves the three nearest documents, and has a chat model answer from them only.

```
ingest:  documents ──▶ embed (openai, embeddings) ──▶ store (http, Qdrant)

ask:     question ──▶ embed ──▶ retrieve (http, Qdrant) ──▶ answer (openai, chat) ──▶ {"answer", "sources"}
```

The models are called with the [OpenAI node](../../README.md#openai-node), Qdrant with the HTTP node. What each step needs from an earlier one (the documents, the question, the retrieved texts) is kept as a [named part](../../README.md#images-audio-and-tensors).

## The services

| Variable | Default | |
|---|---|---|
| `OPENAI_BASE_URL` | `http://localhost:11434/v1` | Ollama on this machine |
| `EMBEDDING_MODEL` | `all-minilm` | 384 dimensions, 46 MB |
| `CHAT_MODEL` | `gemma3` | 3.3 GB |
| `QDRANT_HOST` | `localhost` | |

With Ollama installed on this machine, pull the two models and start Qdrant only:

```sh
ollama pull all-minilm && ollama pull gemma3
cd examples/rag
docker compose up -d qdrant
```

Without Ollama, the Compose file runs it too and downloads the models: `docker compose up -d`.

Create the collection, with the size of the embedding model's vectors:

```sh
curl -X PUT http://localhost:6333/collections/documents -H 'Content-Type: application/json' \
  -d '{"vectors": {"size": 384, "distance": "Cosine"}}'
```

## Index the documents

[`documents.json`](documents.json) holds eight short texts about Service Graph itself. From the repository root:

```sh
./servicegraph examples/rag/ingest.yaml
```

```sh
curl --data-binary @examples/rag/documents.json -H 'Content-Type: application/json' http://localhost:8080/
# {"stored":8}
```

Stop it (Ctrl-C) before starting the next graph, which uses the same port.

## Ask

```sh
./servicegraph examples/rag/ask.yaml
```

```sh
curl -d '{"question": "How do I keep a picture for a later node?"}' -H 'Content-Type: application/json' http://localhost:8080/
```

Run on 17 December 2026 (Ollama 0.20.4, `all-minilm` and `gemma3`, Qdrant 1.20.4, Apple M4 Pro), sources shortened:

```json
{"answer": "Named parts, such as a picture a caller sent, are kept as a value within a transform node and travel with the event so a later node can still use it.",
 "sources": ["A transform node with parts keeps a value, such as the picture a caller sent, as a named part. ...",
             "The media node crops, resizes, blurs and converts images to tensors, ...",
             "A queue in front of a node with overflow drop_oldest keeps a live stream in real time: ..."]}
```

`Why is body.count + 1 an error?` was answered from the document on expressions ("JSON numbers are doubles, and adding an integer to a double results in a type mismatch"). `What is the capital of France?` was answered `I do not know.`: the system message tells the model to answer from the context only, and the context did not hold it.

## On DigitalHub

The embedding model can be a `vllmserve-pooling` or `kubeai-text` service with the `TextEmbedding` feature, and the chat model a `vllmserve-text` or `kubeai-text` service. After `dhcli port-forward`, set `OPENAI_BASE_URL` to the forwarded address, and the two models to the `model_name` of each function; if the two are different services, override one node: `./servicegraph examples/rag/ask.yaml embed.base_url=http://localhost:8001/v1`. Change the size of the collection to that of the embedding model.

## Clean up

```sh
cd examples/rag
docker compose down -v     # removes the collection too
```
