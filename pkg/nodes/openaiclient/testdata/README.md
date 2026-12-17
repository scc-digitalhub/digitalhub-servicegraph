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
| `chat-vllm.json` | vLLM | Written | A chat completion with the extra fields vLLM adds (`reasoning_content`, `stop_reason`, `kv_transfer_params`) |
| `chat-openai-tools.json` | OpenAI API | Written | A chat completion that answers with a tool call and no text |
| `completion.json` | vLLM | Written | A completion cut at `max_tokens` |
| `error-400.json` | vLLM | Written | The error object of the API |
