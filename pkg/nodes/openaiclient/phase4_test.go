// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The Responses API: the messages go in input, with its part types; the
// text of the answer is that of its output_text parts.
func TestResponses(t *testing.T) {
	svc := newService(t, 200, testdata(t, "responses-ollama.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`/v1
operation: responses
model: gemma3
image_detail: low
params:
  instructions: "Answer in five words."
  max_output_tokens: 30
messages:
  - role: user
    content:
      - text: "What colour is this?"
      - expr: 'parts.picture'
      - expr: 'parts.sound'
output: text
`)
	picture := sampleJPEG(t, 8, 8)
	sound := payload.NewPCM(make([]byte, 64), 16000, 16, 1, "lpcm")
	ev, err := streams.Derive(jsonEvent(t, `{}`)).WithBody([]byte(`{}`)).
		WithHeaders(map[string]string{"Content-Type": "application/json"}).
		AddPart("picture", payload.NewEncodedImage(picture, "image/jpeg")).AddPart("sound", sound).Build()
	require.NoError(t, err)
	result := n.process(ev)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Typically, it’s a blue.", string(result.GetBody()))
	assert.Equal(t, "completed", result.GetHeader(HeaderFinishReason))
	assert.Equal(t, "25", result.GetHeader(HeaderInputTokens))
	assert.Equal(t, "9", result.GetHeader(HeaderOutputTokens))

	r := svc.last(t)
	assert.Equal(t, "/v1/responses", r.path)
	assert.NotContains(t, r.body, "messages")
	assert.Equal(t, "Answer in five words.", r.body["instructions"])
	input := r.body["input"].([]any)
	require.Len(t, input, 1)
	assert.Equal(t, []any{
		map[string]any{"type": "input_text", "text": "What colour is this?"},
		map[string]any{"type": "input_image", "image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(picture), "detail": "low"},
		map[string]any{"type": "input_audio", "audio_url": "data:audio/wav;base64," + base64.StdEncoding.EncodeToString(payload.WAV(sound))},
	}, input[0].(map[string]any)["content"])

	// Any audio file the node recognises is an input_audio part, where a
	// chat message takes WAV and MP3 only.
	ogg := []byte("OggS\x00\x02\x00\x00")
	n = nodeFor(t, "base_url: "+svc.URL+"\noperation: responses\nmodel: m\nmessages: [{role: user, content: [{expr: body}]}]\n")
	result = n.process(event(t, ogg, "audio/ogg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	part := svc.last(t).body["input"].([]any)[0].(map[string]any)["content"].([]any)[0]
	assert.Equal(t, map[string]any{"type": "input_audio", "audio_url": "data:audio/ogg;base64," + base64.StdEncoding.EncodeToString(ogg)}, part)
	n = nodeFor(t, "base_url: "+svc.URL+"\nmodel: m\nmessages: [{role: user, content: [{expr: body}]}]\n")
	result = n.process(event(t, ogg, "audio/ogg"))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "WAV or MP3")

	// A caller's request with input as one string is sent as it is.
	n = nodeFor(t, "base_url: "+svc.URL+"\noperation: responses\nmodel: gemma3\ninput_expr: body\noutput: text\n")
	result = n.process(jsonEvent(t, `{"input": "What colour is the sky?"}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "What colour is the sky?", svc.last(t).body["input"])
}

// A conversation passed to the Responses API: the text of an assistant turn
// is output_text, that of the other roles input_text.
func TestResponsesConversation(t *testing.T) {
	svc := newService(t, 200, testdata(t, "responses-ollama.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`
operation: responses
model: m
messages:
  - expr: body.history
  - role: user
    content:
      - text: "And now?"
      - expr: parts.picture
output: text
`)
	ev, err := streams.Derive(jsonEvent(t, `{}`)).WithBody([]byte(`{"history": [
		{"role": "user", "content": [{"type": "input_text", "text": "Hi"}]},
		{"role": "assistant", "content": ["Hello.", "How can I help?"]},
		{"role": "assistant", "content": "One string stays one string."}]}`)).
		WithHeaders(map[string]string{"Content-Type": "application/json"}).
		AddPart("picture", payload.NewEncodedImage(sampleJPEG(t, 4, 4), "image/jpeg")).Build()
	require.NoError(t, err)
	result := n.process(ev)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	input := svc.last(t).body["input"].([]any)
	require.Len(t, input, 4)
	assert.Equal(t, []any{map[string]any{"type": "input_text", "text": "Hi"}}, input[0].(map[string]any)["content"])
	assert.Equal(t, []any{
		map[string]any{"type": "output_text", "text": "Hello."},
		map[string]any{"type": "output_text", "text": "How can I help?"},
	}, input[1].(map[string]any)["content"])
	assert.Equal(t, "One string stays one string.", input[2].(map[string]any)["content"])
	user := input[3].(map[string]any)["content"].([]any)
	assert.Equal(t, map[string]any{"type": "input_text", "text": "And now?"}, user[0])
	assert.Equal(t, "input_image", user[1].(map[string]any)["type"])

	// A picture in an assistant turn has no part type in the API: 422,
	// before the call.
	calls := svc.calls()
	n = nodeFor(t, "base_url: "+svc.URL+"\noperation: responses\nmodel: m\nmessages:\n  - role: assistant\n    content: [{text: 'Here it is:'}, {expr: parts.picture}]\n")
	result = n.process(ev)
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "an assistant message of the Responses API takes only text")
	assert.Equal(t, calls, svc.calls())

	// In a chat request, an assistant turn may hold a picture (the server
	// decides).
	chat := nodeFor(t, "base_url: "+svc.URL+"\nmodel: m\nmessages:\n  - role: assistant\n    content: [{text: 'Here it is:'}, {expr: parts.picture}]\n")
	assert.NotEqual(t, 422, chat.process(ev).GetStatus())
}

// Why an answer of the Responses API stopped: the reason of an incomplete
// one, as the OpenAI API gives it; Ollama says completed for an answer cut
// at max_output_tokens.
func TestResponsesFinishReason(t *testing.T) {
	for file, reason := range map[string]string{
		"responses-openai-incomplete.json": "max_output_tokens",
		"responses-ollama-truncated.json":  "completed",
	} {
		svc := newService(t, 200, testdata(t, file))
		result := nodeFor(t, "base_url: "+svc.URL+"\noperation: responses\nmodel: m\nparams: {input: hi}\noutput: text\n").
			process(jsonEvent(t, `{}`))
		require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
		assert.Equal(t, reason, result.GetHeader(HeaderFinishReason), file)
		assert.Equal(t, "16", result.GetHeader(HeaderOutputTokens), file)
	}
	// No message in the output (only a function call): no text.
	svc := newService(t, 200, `{"status": "completed", "output": [{"type": "function_call", "name": "lookup", "arguments": "{}"}]}`)
	result := nodeFor(t, "base_url: "+svc.URL+"\noperation: responses\nmodel: m\nparams: {input: hi}\noutput: text\n").process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "no text (finish_reason: completed)")
}

// Embeddings as a tensor: base64 (recorded from Ollama) or lists of numbers,
// in the order of their index, as one FP32 tensor [inputs, dimensions].
func TestEmbeddingsAsATensor(t *testing.T) {
	svc := newService(t, 200, testdata(t, "embeddings-ollama-base64.json"))
	n := nodeFor(t, "base_url: "+svc.URL+"\noperation: embeddings\nmodel: all-minilm\nparam_exprs: {input: body}\noutput: tensor\ntensor_name: input__0\n")
	result := n.process(jsonEvent(t, `["a", "b"]`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "base64", svc.last(t).body["encoding_format"])
	tensor, ok := streams.MainPart(result).(*payload.Tensor)
	require.True(t, ok, "the content is a tensor")
	assert.Equal(t, "input__0", tensor.Name())
	assert.Equal(t, "FP32", tensor.DataType())
	assert.Equal(t, []int64{2, 384}, tensor.Shape())
	var floats map[string]any
	require.NoError(t, json.Unmarshal([]byte(testdata(t, "embeddings.json")), &floats))
	first := floats["data"].([]any)[0].(map[string]any)["embedding"].([]any)
	assert.InDelta(t, first[0].(float64), float64(math.Float32frombits(binary.LittleEndian.Uint32(tensor.Data()[0:4]))), 1e-6,
		"the base64 vectors are the floats of the same request without base64")
	assert.Equal(t, "6", result.GetHeader(HeaderInputTokens))

	// Lists of numbers, given out of order; output_expr sees the tensor.
	svc = newService(t, 200, `{"data": [{"index": 1, "embedding": [3, 4]}, {"index": 0, "embedding": [1, 2]}]}`)
	n = nodeFor(t, "base_url: "+svc.URL+"\noperation: embeddings\nmodel: m\nparams: {input: [x, y], encoding_format: float}\noutput: tensor\noutput_expr: '{\"shape\": body.shape, \"name\": body.name}'\n")
	result = n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, `{"shape": [2, 2], "name": "embeddings"}`, string(result.GetBody()))
	assert.Equal(t, "float", svc.last(t).body["encoding_format"], "an encoding the request sets is kept")

	n = nodeFor(t, "base_url: "+svc.URL+"\noperation: embeddings\nmodel: m\nparams: {input: [x, y]}\noutput: tensor\n")
	tensor = streams.MainPart(n.process(jsonEvent(t, `{}`))).(*payload.Tensor)
	values := make([]float32, 4)
	for i := range values {
		values[i] = math.Float32frombits(binary.LittleEndian.Uint32(tensor.Data()[4*i:]))
	}
	assert.Equal(t, []float32{1, 2, 3, 4}, values, "in the order of the inputs")

	for body, problem := range map[string]string{
		`{"data": [{"index": 0, "embedding": [1, 2]}, {"index": 1, "embedding": [1]}]}`: "different sizes",
		`{"data": [{"index": 0, "embedding": "not base64!"}]}`:                          "not base64",
		`{"data": []}`: "no embeddings",
		`{"data": [{"index": 0, "embedding": [1]}, {"index": 0, "embedding": [2]}]}`: "index out of order",
	} {
		bad := newService(t, 200, body)
		result := nodeFor(t, "base_url: "+bad.URL+"\noperation: embeddings\nmodel: m\nparams: {input: x}\noutput: tensor\n").process(jsonEvent(t, `{}`))
		assert.Equal(t, 502, result.GetStatus(), body)
		assert.Contains(t, string(result.GetBody()), problem, body)
	}
}

// The limit of tokens per minute counts the usage the service reports, and
// refuses events with 429 and the time to wait while it is reached.
func TestTokenLimit(t *testing.T) {
	svc := newService(t, 200, `{"model": "m", "choices": [{"message": {"content": "ok"}, "finish_reason": "stop"}],
		"usage": {"prompt_tokens": 40, "completion_tokens": 20, "total_tokens": 60}}`)
	conf, err := parseConfiguration(specOf(t, "base_url: "+svc.URL+"\nmodel: m\nmessages: [{role: user, content: hi}]\nmax_tokens_per_minute: 100\n"))
	require.NoError(t, err)
	n := newNode(conf, "limited", nil, metrics.ForTokens("limited"))
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	n.limit.now = func() time.Time { return now }
	before := limited(t, "limited")

	assert.Equal(t, 200, n.process(jsonEvent(t, `{}`)).GetStatus(), "60 tokens used of 100")
	now = now.Add(20 * time.Second)
	assert.Equal(t, 200, n.process(jsonEvent(t, `{}`)).GetStatus(), "below the limit before the call; 120 after it")
	now = now.Add(10 * time.Second)
	refused := n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 429, refused.GetStatus())
	assert.Equal(t, "30", refused.GetHeader("Retry-After"), "the first call expires 60 s after it ended")
	var refusal map[string]map[string]any
	require.NoError(t, json.Unmarshal(refused.GetBody(), &refusal), "the error format of the API")
	assert.Contains(t, refusal["error"]["message"], "limit of 100 tokens per minute")
	assert.Equal(t, "rate_limit_exceeded", refusal["error"]["type"])
	assert.Equal(t, "rate_limit_exceeded", refusal["error"]["code"])
	assert.Equal(t, 2, svc.calls(), "a refused event does not call the service")
	assert.Equal(t, before+1, limited(t, "limited"))

	now = now.Add(30 * time.Second)
	assert.Equal(t, 200, n.process(jsonEvent(t, `{}`)).GetStatus(), "the first call expired: 60 tokens in the minute")
}

func TestTokenLimitWindow(t *testing.T) {
	l := newTokenLimit(100)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	l.add(70)
	now = now.Add(30 * time.Second)
	l.add(50)
	wait, ok := l.allow()
	assert.False(t, ok)
	assert.Equal(t, 30*time.Second, wait, "after the 70 expire, 50 remain")
	now = now.Add(30 * time.Second)
	_, ok = l.allow()
	assert.True(t, ok)
	l.add(60) // 110 in the minute; once the 50 expire, 60 remain
	wait, ok = l.allow()
	assert.False(t, ok)
	assert.Equal(t, 30*time.Second, wait)
	assert.Nil(t, newTokenLimit(0), "no limit")
	_, ok = (*tokenLimit)(nil).allow()
	assert.True(t, ok)
}

// limited reads servicegraph_openai_limited_total for a node.
func limited(t *testing.T, node string) float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "servicegraph_openai_limited_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "node" && label.GetValue() == node {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}
