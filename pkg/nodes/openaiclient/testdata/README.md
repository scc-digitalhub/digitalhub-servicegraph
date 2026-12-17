<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Responses used by the tests

The responses of the servers the node is tested against, in the form each gives them. Three were recorded from a running server; the others were written by hand from the documentation and source of each server, and should be replaced by recorded ones when a vLLM server and the OpenAI API are at hand.

| File | Server | How | What it shows |
|---|---|---|---|
| `chat-ollama.json` | Ollama 0.20.4, `gemma3` | Recorded on 17 December 2026 | A chat completion asked for JSON without `response_format`: the JSON is in a Markdown code fence, followed by an explanation |
| `embeddings.json` | Ollama 0.20.4, `all-minilm` | Recorded on 17 December 2026 | Two embeddings of 384 dimensions; `usage` without output tokens |
| `transcription-speaches.json` | Speaches (`latest-cpu` image of 17 December 2026), `Systran/faster-whisper-small` | Recorded on 17 December 2026, from `examples/voice-assistant/question.wav` | A transcription as JSON. With `response_format: text` the same server answers `text/plain; charset=utf-8`, and its speech is `audio/mp3` |
| `chat-ollama-stream.txt`, `chat-ollama-nostream.json` | Ollama 0.20.4, `gemma3` | Recorded on 17 December 2026 | The same chat request (temperature 0, seed 7, 40 tokens), streamed with `include_usage` and not: the stream assembles into the document |
| `completion-ollama-stream.txt`, `completion-ollama-nostream.json` | Ollama 0.20.4, `gemma3` | Recorded on 17 December 2026 | The same for a completion; every chunk carries a usage of zeros, the last the real one |
| `chat-vllm-stream.txt`, `chat-vllm-reasoning.json` | vLLM | Written | A streamed answer of a reasoning model (`reasoning_content`), its usage in a chunk of its own, and the document vLLM gives without streaming |
| `chat-openai-tools-stream.txt` | OpenAI API | Written | A tool call streamed with its arguments in pieces; `chat-openai-tools.json` is the same answer without streaming |
| `responses-ollama.json` | Ollama 0.20.4, `gemma3` | Recorded on 17 December 2026 | An answer of the Responses API: `instructions`, an `input_text` part, `output_text` in a `message` item |
| `responses-ollama-truncated.json` | Ollama 0.20.4, `gemma3` | Recorded on 17 December 2026 | An answer cut at `max_output_tokens` (16 output tokens), which Ollama reports as `completed`, without `incomplete_details` |
| `responses-openai-incomplete.json` | OpenAI API | Written | The same case as the OpenAI API reports it: `incomplete`, with the reason `max_output_tokens` |
| `embeddings-ollama-base64.json` | Ollama 0.20.4, `all-minilm` | Recorded on 17 December 2026 | Embeddings with `encoding_format: base64`: the little-endian 32-bit floats of each vector, which decode to the values of `embeddings.json` |
| `chat-vllm.json` | vLLM | Written | A chat completion with the extra fields vLLM adds (`reasoning_content`, `stop_reason`, `kv_transfer_params`) |
| `chat-openai-tools.json` | OpenAI API | Written | A chat completion that answers with a tool call and no text |
| `completion.json` | vLLM | Written | A completion cut at `max_tokens` |
| `error-400.json` | vLLM | Written | The error object of the API |
