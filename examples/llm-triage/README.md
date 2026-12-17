<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Routing messages with a language model

A help desk receives messages; each must go to a queue. Two ways of deciding, each one graph:

- [`pipeline.yaml`](pipeline.yaml): a chat model classifies the message under a JSON schema (a category from a closed list, whether it is urgent, a summary), and a [switch](../../README.md#switch-node) routes on the answer.
- [`pipeline-embeddings.yaml`](pipeline-embeddings.yaml): one embeddings call, and the message goes to the category whose description it is most similar to (the `cosine` [function](../../README.md#functions)). Faster and cheaper; it knows nothing of urgency and writes no summary.

The routing depends on fields with a fixed set of values (`category` is an `enum` of the schema), never on text the model wrote. The node parses the answer as JSON (`output: json`) and fails the event with 502 if the model did not give JSON, so a malformed answer cannot be routed by accident.

## Run

Ollama on this machine, with the two models (`ollama pull gemma3 && ollama pull all-minilm`), or `docker compose up -d` in this folder to run it in a container. Any other OpenAI-compatible server: set `OPENAI_BASE_URL`, `OPENAI_API_KEY`, `CHAT_MODEL` and `EMBEDDING_MODEL`.

From the repository root:

```sh
./servicegraph examples/llm-triage/pipeline.yaml
```

```sh
curl -d '{"message": "The app crashes every time I upload a photo. Our whole team is blocked and cannot work!"}' \
  -H 'Content-Type: application/json' http://localhost:8080/
```

## What to expect

Run on 17 December 2026 (Ollama 0.20.4, `gemma3` and `all-minilm`, Apple M4 Pro). The chat model (`pipeline.yaml`):

| Message | Category | Urgent | Queue |
|---|---|---|---|
| I was charged twice for my subscription this month, please refund one of the payments. | billing | true | on-call |
| The app crashes every time I upload a photo. Our whole team is blocked and cannot work! | technical | true | on-call |
| What are your opening hours on Saturday? | information | false | front-desk |
| Bonjour | information | false | front-desk |

```json
{"category": "technical", "urgent": true, "queue": "on-call",
 "summary": "The app crashes every time a photo is uploaded, blocking the entire team and preventing them from working.",
 "message": "The app crashes every time I upload a photo. Our whole team is blocked and cannot work!"}
```

The double charge is urgent because the system message says that losing money now is; change the rule there.

The embeddings (`pipeline-embeddings.yaml`, scores shortened):

| Message | billing | technical | information | Queue |
|---|---|---|---|---|
| Charged twice... | 0.63 | 0.13 | 0.05 | accounts |
| The app crashes... | 0.14 | 0.50 | 0.03 | support |
| Opening hours... | 0.07 | −0.02 | 0.57 | front-desk |
| Bonjour | 0.09 | 0.04 | 0.03 | front-desk (no category above 0.25) |
