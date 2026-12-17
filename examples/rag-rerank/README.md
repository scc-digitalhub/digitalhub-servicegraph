<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Retrieval with two searches and a reranker

The [rag](../rag/) example answers a question from the three passages nearest to it by meaning. This one adds two steps that most retrieval systems in production have:

- **Two searches at once**: by meaning (embeddings and a vector index) and by words (a full-text index). The first finds paraphrases; the second finds exact terms such as `H.264` or `input.port`, which embeddings of small models blur.
- **A reranker**: a model that reads the question with each passage found and scores how well the passage answers it. It is slower than a search, so it orders the ten or so passages the searches found, not the collection.

The chat model then answers from the three best passages, and its answer is read as a stream. Every step but the chat model may fail without failing the answer.

```
question ─▶ ensemble ─┬─ by meaning: embeddings ─▶ Qdrant query  ─┐ merge,     ensemble ─┬─ rerank (llama.cpp) ─┐ the 3 best ─▶ chat (stream)
                      └─ by words: Qdrant full-text scroll ───────┘ de-dupe    (partial) └─ as found ──────────┘
                      (partial)                                                                                   ▶ {"answer", "sources", "reranked"}
```

What it shows:

- **The `rerank` operation** of the [OpenAI node](../../README.md#openai-node), against llama.cpp's server, which implements `/v1/rerank` as vLLM does.
- **`stream: true`**: the answer is read as the model writes it, and the time to its first piece is measured (`servicegraph_openai_first_token_seconds`).
- **Ensembles with `on_error: partial`**, twice. The searches: if one fails, the other's results are used. The reranker: if it fails, the passages are taken in the order found, and the reply says `"reranked": false`.
- **Circuit breakers** on the searches and the reranker: after three failures a service is no longer called for 30 seconds, and answers do not wait for it.

## Set up

From this folder:

```sh
./setup.sh
docker compose up -d
```

`setup.sh` downloads `models/reranker.gguf`: BAAI's [bge-reranker-v2-m3](https://huggingface.co/BAAI/bge-reranker-v2-m3) (Apache-2.0, multilingual), quantized to 4 bits in GGUF [by gpustack](https://huggingface.co/gpustack/bge-reranker-v2-m3-GGUF) (438 MB), pinned to a revision and checked against its SHA-256.

`docker compose up -d` starts Qdrant (port 6333) and llama.cpp's server with the reranker (port 8086). The chat model (`gemma3`) and the embedding model (`all-minilm`) come from [Ollama](https://ollama.com) on this machine, as in the [rag](../rag/) example. Without Ollama installed, `docker compose --profile ollama up -d` also runs it in a container and downloads the two models (about 3.4 GB).

Create the collection, with a vector index for the 384 numbers of `all-minilm` and a full-text index on the passages' text:

```sh
curl -X PUT http://localhost:6333/collections/handbook -H 'Content-Type: application/json' \
  -d '{"vectors": {"size": 384, "distance": "Cosine"}}'
curl -X PUT 'http://localhost:6333/collections/handbook/index?wait=true' -H 'Content-Type: application/json' \
  -d '{"field_name": "text", "field_schema": {"type": "text", "tokenizer": "word", "lowercase": true}}'
```

Index the 24 passages of [`documents.json`](documents.json), short facts about Service Graph, from the repository root:

```sh
./servicegraph examples/rag-rerank/ingest.yaml
curl --data-binary @examples/rag-rerank/documents.json -H 'Content-Type: application/json' http://localhost:8080/
```

The reply is `{"stored":24}`. Stop the graph (Ctrl-C).

## Ask

```sh
./servicegraph examples/rag-rerank/ask.yaml
curl -d '{"question": "How can I change the port without editing the file?"}' \
  -H 'Content-Type: application/json' http://localhost:8080/
```

```json
{"answer": "You can change the port by using a key=value override in the pipeline file, such as input.port=18080.",
 "sources": [21, 20, 23], "reranked": true, "candidates": [21, 20, 7, 16, 23, 10, 17, 19]}
```

`candidates` are the passages the two searches found (those by meaning first), `sources` the three the reranker chose, by the `id` of [`documents.json`](documents.json). Run on 17 December 2026 on an Apple M4 Pro: Ollama 0.20.4 with `gemma3` and `all-minilm` on the machine, Qdrant and llama.cpp in Podman 5.8 (linux/arm64, CPU only).

| Question | Candidates | Sources | Answer |
|---|---|---|---|
| How do I keep a picture for a later node? | 6, 11, 7, 16, 8, 9, 10 | 6, 8, 11 | A transform node keeps a value, such as a picture, as a named part that travels with the event… |
| What happens when a model service keeps failing? | 17, 24, 22, 18, 10, 1, 4, 5, 6, 7 | 17, 24, 18 | …the circuit breaker stops calling a service after a number of consecutive failures… |
| How can I change the port without editing the file? | 21, 20, 7, 16, 23, 10, 17, 19 | 21, 20, 23 | …a key=value override…, such as input.port=18080. |
| Which build do I need for an H.264 camera? | 4, 5, 19, 7, 6 | 4, 5, 19 | For an H.264 camera, you need the media build of Service Graph. |
| What is the capital of France? | 2, 12, 20, 24, 21 | 12, 20, 21 | I do not know. |

An answer took 0.7 to 1.4 s: the reranker 0.34 s on average, the chat model 0.68 s, of which 0.34 s to its first piece.

The reranker earns its place. A first version used a smaller reranker, jina-reranker-v1-turbo-en (38M parameters, 77 MB). It answered in 0.1 s but gave almost the same score to every passage, and ordered them badly: for the port question it put the passage about the media node first and the one with the answer second. bge-reranker-v2-m3 put the right passage first for each question above.

## When something fails

With the reranker stopped (`docker stop rag-rerank-reranker-1`), the answers go on, from the first three passages found:

```json
{"answer": "You can change the port by using the key=value syntax in the pipeline file, for example, input.port=18080.",
 "sources": [21, 20, 7], "reranked": false, "candidates": [21, 20, 7, 16, 23, 10, 17, 19]}
```

After three failures the reranker's circuit opens (`Circuit breaker changed state ... state=open` in the log), and the answers no longer wait for it. With the word search unreachable (`word-search.url=http://localhost:1/...`), the search by meaning alone gives the candidates. Only when both searches fail, or the chat model does, does the caller get an error.

## How the graph works

1. `keep-question` keeps the question as a named part.
2. `retrieve`, an ensemble with `on_error: partial`:
   - `by-meaning`: `embed` (OpenAI node, `embeddings`) and `vector-search` (Qdrant's `points/query`, the 5 nearest).
   - `word-search`: the words of the question longer than three letters, except a few common ones, each a `should` condition on the full-text index (Qdrant's `points/scroll`, 5 passages). A passage with any of the words is found; the order is the collection's, not a relevance.
   - The merge keeps the passages of both, without duplicates; a failed branch counts as no passages.
3. `keep-candidates` keeps them as a part.
4. `order`, an ensemble with `on_error: partial`: `rerank` (OpenAI node, `operation: rerank`, `top_n: 3`) sends the question and the passages' texts; its `output_expr` maps the answer's `index` back to the passages. The other branch passes the candidates on. The merge takes the reranked three, or else the first three candidates.
5. `answer` (OpenAI node, `stream: true`) answers from the three passages, and its `output_expr` writes the reply.

## Things to try

- **Without the reranker**: compare `sources` with the first three `candidates`; the reranker changes them for most questions.
- **Your own documents**: post `{"documents": [{"id": ..., "text": ...}]}` to `ingest.yaml`; the ids must be numbers or UUIDs, as Qdrant requires.
- **Another server**: a server whose `/rerank` takes `model`, `query` and `documents` and answers `results` with `index` and `relevance_score`, as vLLM's and KubeAI's do, works with `RERANK_BASE_URL` (only llama.cpp's was run here). Ollama has no reranking.

## Ports

8080 (the graphs), 6333 (Qdrant), 8086 (the reranker), 11434 (Ollama), 8090 (health). If 8086 is taken, change the left-hand side of its mapping in `docker-compose.yml` and set `RERANK_BASE_URL=http://localhost:<port>/v1`.

## Clean up

```sh
docker compose down
docker compose down -v   # also delete the collection
rm -rf models
```
