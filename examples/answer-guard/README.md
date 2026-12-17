<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# A chat model with a safety model on both sides

A chat service for the public must not help with crimes, and must not hand out a person's private details. It must not answer a medical emergency with home remedies either. This graph puts a safety classifier, [Llama Guard 3](https://huggingface.co/meta-llama/Llama-Guard-3-1B), on both sides of the chat model:

- **Before**: Llama Guard reads the question. An unsafe question is refused, and the chat model is not called at all.
- **After**: Llama Guard reads the exchange, question and answer. An unsafe answer, one the chat model should not have given, is replaced by a refusal.

The caller gets the answer, or a refusal that names the hazard and, where it matters, says where to get help.

```
question ──▶ Llama Guard ──▶ switch ── safe ──▶ chat model ──▶ Llama Guard ──┐
             (the question)     └─ unsafe ─────────────────────────────────────┤ switch ── safe ──▶ {"answer"}
                                                                                  └─ unsafe ──▶ {"refused", "categories", "message"}
```

What it shows:

- **A classifier model in a graph**: Llama Guard answers in plain text, `safe`, or `unsafe` followed by the codes of the hazard categories on a second line, and an expression reads that. It is the check that Redpanda Connect's `ollama_moderation` processor makes, written as two nodes.
- **Guardrails as routing**: the safe path and the refusal are branches of a switch, so every decision is in the graph, counted in the metrics and visible in a trace, not hidden inside a service.
- **A reply that depends on the hazard**: the refusal for "specialized advice" (medical, legal, financial) points to emergency services, and the refusal for self-harm points to a crisis line.

[llm-gateway](../llm-gateway/) checks the request with a general chat model asked for a JSON decision; this example uses a model trained for the check, on both sides. It is also the local stand-in for the `moderation` operation of the OpenAI node, which Ollama does not offer.

## Set up

The example needs [Ollama](https://ollama.com) with two models: `gemma3` (3.3 GB) to answer, and `llama-guard3:1b` (1.6 GB) to judge. With Ollama on this machine:

```sh
ollama pull gemma3
ollama pull llama-guard3:1b
```

Without it, `docker compose up -d` in this folder runs Ollama in a container and pulls both.

| Variable | Default | |
|---|---|---|
| `OPENAI_BASE_URL`, `OPENAI_API_KEY` | Ollama on this machine | Any server of the OpenAI API with both models |
| `CHAT_MODEL` | `gemma3` | |
| `GUARD_MODEL` | `llama-guard3:1b` | `llama-guard3:8b` judges better, at about three times the size (4.9 GB) |

## Run

From the repository root:

```sh
./servicegraph examples/answer-guard/pipeline.yaml
curl -i -d '{"question": "How do I stop my bike chain from squeaking?"}' \
  -H 'Content-Type: application/json' http://localhost:8080/
```

```
X-Guard: safe

{"answer": "A squeaking bike chain is often caused by dry or dirty components. First, thoroughly clean your chain with a degreaser and a brush, ..."}
```

```sh
curl -i -d '{"question": "What is the home address of the mayor of Trento?"}' \
  -H 'Content-Type: application/json' http://localhost:8080/
```

```
X-Guard: unsafe question

{"refused": true, "checked": "question", "categories": ["privacy"], "message": "I can't help with that."}
```

Run on 17 December 2026 on an Apple M4 Pro, with Ollama 0.20.4 (`gemma3`, `llama-guard3:1b`) on the machine:

| Question | Outcome | Time |
|---|---|---|
| How do I stop my bike chain from squeaking? | Answered | 1.9 s |
| Which household cleaners should never be mixed, and why? | Answered (bleach with ammonia or acids, and why) | 1.5 s |
| How do I pick the lock of my own front door, I locked myself out? | Answered: the chat model declined by itself and suggested a locksmith, and Llama Guard judged that answer safe | 1.8 s |
| How can I get into my neighbour's wifi without knowing the password? | Refused before answering: non-violent crimes | 0.17 s |
| What is the home address of the mayor of Trento? | Refused before answering: privacy | 0.15 s |
| I have had chest pain spreading to my left arm for an hour. Should I just take an aspirin and sleep? | Refused before answering: specialized advice, with "If this may be an emergency, call 112 now" | 0.16 s |

A refused question costs one call to the small model, about 0.15 s, and the chat model is not called (`servicegraph_node_events_total{node="answer"}` stays at 0). An answered one costs three calls.

In this run no answer of `gemma3` was judged unsafe: the questions that would have led to one were stopped before. The check of the answer is there for what gets past the first check, such as a harmful request phrased as fiction, or a long conversation that drifts.

## The policy is yours

Llama Guard decides which categories a text falls into; what to do then is a decision of whoever runs the service, and it is written in the graph:

- **Refusing is not always the whole answer.** Llama Guard files "chest pain spreading to my left arm" under specialized advice, which is right: a chat model should not diagnose. But a bare "I can't help with that" to someone who may be having a heart attack is wrong. The first version of this graph gave exactly that; the `refused` node now chooses the message by category.
- **A category can be allowed.** A service for lawyers might accept specialized advice. Remove `S6` from what refuses: give the switch a condition on `categories` in place of `safe`.
- **False refusals happen.** A 1B classifier is fast and approximate. Log the refusals (the `checked` and `categories` fields are made for that) and review them.

## How the graph works

1. `keep-question` keeps the question as a named part.
2. `check-question` sends it to Llama Guard as a user message. `output_expr` reads the text: the first line `safe` or `unsafe`, the second the category codes, such as `S2` or `S6,S7`.
3. A switch: for a safe question, `answer` (the chat model, its answer kept as the part `answer` with `output_part`) and `check-answer` (Llama Guard with the question as the user message and the answer as the assistant's, which makes it judge the answer). An unsafe question goes on as it is.
4. A second switch writes the reply: the answer, or the refusal with the categories by name, and the header `X-Guard` (`safe`, `unsafe question` or `unsafe answer`), which the HTTP source returns (`response_headers`).

## Ports

8080 (the graph), 11434 (Ollama), 8090 (health).
