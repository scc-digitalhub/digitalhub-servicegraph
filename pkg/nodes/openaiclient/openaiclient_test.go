// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// service is a stand-in for a server of the API: it records the requests it
// receives and answers with a fixed response.
type service struct {
	*httptest.Server
	mu       sync.Mutex
	requests []recorded
}

type recorded struct {
	path    string
	query   string
	headers http.Header
	body    map[string]any
}

func newService(t *testing.T, status int, response string, headers ...string) *service {
	t.Helper()
	s := &service{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil {
			t.Errorf("the request is not a JSON object: %v: %s", err, data)
		}
		s.mu.Lock()
		s.requests = append(s.requests, recorded{path: r.URL.Path, query: r.URL.RawQuery, headers: r.Header.Clone(), body: body})
		s.mu.Unlock()
		for i := 0; i+1 < len(headers); i += 2 {
			w.Header().Set(headers[i], headers[i+1])
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *service) last(t *testing.T) recorded {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.requests, "the service was not called")
	return s.requests[len(s.requests)-1]
}

func (s *service) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func testdata(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(data)
}

// specOf reads a spec written in YAML, as a graph holds it.
func specOf(t *testing.T, text string) map[string]any {
	t.Helper()
	var spec map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(text), &spec))
	return spec
}

func nodeFor(t *testing.T, text string) *node {
	t.Helper()
	conf, err := parseConfiguration(specOf(t, text))
	require.NoError(t, err)
	return newNode(conf, "test-node", nil, nil)
}

func event(t *testing.T, body []byte, contentType string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), body, "http://graph/", "POST",
		map[string]string{"Content-Type": contentType, "Authorization": "Bearer caller-secret", "Cookie": "session=1"},
		map[string]string{"q": "How many dogs?"}, 200)
	require.NoError(t, err)
	streams.Admit(ev)
	return ev
}

func jsonEvent(t *testing.T, body string) streams.Event {
	return event(t, []byte(body), "application/json")
}

func sampleJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{byte(x), byte(y), 90, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func content(t *testing.T, r recorded, message int) any {
	t.Helper()
	messages, ok := r.body["messages"].([]any)
	require.True(t, ok, "the request has messages: %v", r.body)
	require.Greater(t, len(messages), message)
	return messages[message].(map[string]any)["content"]
}

// A chat request with text: the path, the headers and the fields of the
// request, and the text of the answer with what the document says about it.
func TestChatWithText(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`/v1/
api_key: sk-test-key
model: Qwen/Qwen2.5-VL-7B-Instruct
query: {api-version: "2025-01-01"}
headers: {OpenAI-Organization: org-1}
params:
  temperature: 0
  max_tokens: 200
messages:
  - role: system
    content: "Answer with {braces}, \"quotes\" and ${dollars} as they are."
  - role: user
    content:
      - text: "Question:"
      - expr: 'body.question'
output: text
`)
	ev := jsonEvent(t, `{"question": "What is in the picture?"}`)
	result := n.process(ev)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Four dogs sit on the grass in front of a fence.", string(result.GetBody()))
	assert.Equal(t, "text/plain; charset=utf-8", result.GetContentType())
	assert.Equal(t, ev.GetID(), result.GetID(), "the result continues the event")
	assert.Equal(t, "Qwen/Qwen2.5-VL-7B-Instruct", result.GetHeader(HeaderModel))
	assert.Equal(t, "stop", result.GetHeader(HeaderFinishReason))
	assert.Equal(t, "312", result.GetHeader(HeaderInputTokens))
	assert.Equal(t, "13", result.GetHeader(HeaderOutputTokens))

	r := svc.last(t)
	assert.Equal(t, "/v1/chat/completions", r.path)
	assert.Equal(t, "api-version=2025-01-01", r.query)
	assert.Equal(t, "Bearer sk-test-key", r.headers.Get("Authorization"), "the node's key, not the caller's")
	assert.Equal(t, "application/json", r.headers.Get("Content-Type"))
	assert.Equal(t, "org-1", r.headers.Get("OpenAI-Organization"))
	assert.Equal(t, string(ev.GetID()), r.headers.Get(streams.EventIDHeader))
	assert.Empty(t, r.headers.Get("Cookie"), "nothing of the caller is forwarded by default")
	assert.Equal(t, "Qwen/Qwen2.5-VL-7B-Instruct", r.body["model"])
	assert.Equal(t, 0.0, r.body["temperature"])
	assert.Equal(t, 200.0, r.body["max_tokens"])
	assert.NotContains(t, r.body, "stream")
	assert.Equal(t, `Answer with {braces}, "quotes" and ${dollars} as they are.`, content(t, r, 0),
		"text is literal")
	assert.Equal(t, "Question:\nWhat is in the picture?", content(t, r, 1),
		"a message whose entries are all text is one string")
	assert.Equal(t, "user", r.body["messages"].([]any)[1].(map[string]any)["role"])
}

// A picture in a message becomes an image part with a data URL; a decoded
// video frame is encoded once, as a JPEG.
func TestChatWithAnImage(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`/v1
model: m
image_detail: low
messages:
  - role: user
    content:
      - expr: 'origin.fields.?q.orValue("Describe the picture.")'
      - expr: 'body'
output: text
`)
	picture := sampleJPEG(t, 32, 24)
	result := n.process(event(t, picture, "image/jpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))

	parts := content(t, svc.last(t), 0).([]any)
	require.Len(t, parts, 2)
	assert.Equal(t, map[string]any{"type": "text", "text": "How many dogs?"}, parts[0])
	imageURL := parts[1].(map[string]any)["image_url"].(map[string]any)
	assert.Equal(t, "image_url", parts[1].(map[string]any)["type"])
	assert.Equal(t, "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(picture), imageURL["url"])
	assert.Equal(t, "low", imageURL["detail"])
	assert.Empty(t, svc.last(t).headers.Get("Authorization"), "no key: no Authorization header")

	// A decoded frame.
	yuv := make([]byte, 16*8*3/2)
	frame, err := payload.NewI420Image(yuv, 16, 8, 80)
	require.NoError(t, err)
	frameEvent, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(frame).Build()
	require.NoError(t, err)
	result = n.process(frameEvent)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	url := content(t, svc.last(t), 0).([]any)[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	assert.True(t, strings.HasPrefix(url, "data:image/jpeg;base64,/9j/"), url[:40])
}

// The crops of a picture are as many images; the number of media items of a
// request is limited.
func TestChatWithAListOfImages(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	spec := `
base_url: ` + svc.URL + `
model: m
max_media_items: 3
messages:
  - role: user
    content:
      - text: "One breed per picture."
      - expr: 'parts.crops'
`
	n := nodeFor(t, spec)
	crops := func(count int) streams.Event {
		items := make([]streams.Part, count)
		for i := range items {
			items[i] = payload.NewEncodedImage(sampleJPEG(t, 8, 8), "image/jpeg")
		}
		ev, err := streams.Derive(jsonEvent(t, `{}`)).WithBody([]byte(`{}`)).
			WithHeaders(map[string]string{"Content-Type": "application/json"}).AddPart("crops", payload.NewList(items)).Build()
		require.NoError(t, err)
		return ev
	}
	result := n.process(crops(3))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	parts := content(t, svc.last(t), 0).([]any)
	require.Len(t, parts, 4)
	for _, part := range parts[1:] {
		assert.Equal(t, "image_url", part.(map[string]any)["type"])
	}

	calls := svc.calls()
	result = n.process(crops(4))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "max_media_items")
	assert.Equal(t, calls, svc.calls(), "the service is not called")
}

// Audio: an audio buffer is a WAV file, MP3 bytes are sent as they are,
// other bytes are refused.
func TestChatWithAudio(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`
model: m
messages:
  - role: user
    content:
      - text: "What language is this?"
      - expr: 'body'
`)
	audio := payload.NewPCM(make([]byte, 320), 16000, 16, 1, "lpcm")
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(audio).Build()
	require.NoError(t, err)
	result := n.process(ev)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	input := content(t, svc.last(t), 0).([]any)[1].(map[string]any)
	assert.Equal(t, "input_audio", input["type"])
	audioPart := input["input_audio"].(map[string]any)
	assert.Equal(t, "wav", audioPart["format"])
	assert.Equal(t, base64.StdEncoding.EncodeToString(payload.WAV(audio)), audioPart["data"])

	mp3 := append([]byte("ID3\x04\x00\x00"), make([]byte, 20)...)
	result = n.process(event(t, mp3, "audio/mpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	audioPart = content(t, svc.last(t), 0).([]any)[1].(map[string]any)["input_audio"].(map[string]any)
	assert.Equal(t, "mp3", audioPart["format"])

	result = n.process(event(t, []byte{1, 2, 3, 4}, "application/octet-stream"))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "neither an image")
}

// Messages from an expression, values with no form in a message, and maps
// written by hand.
func TestMessagesFromExpressions(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`
model: m
messages:
  - role: system
    content: "Be brief."
  - expr: 'body.history'
  - role: user
    content:
      - expr: '{"type": "image_url", "image_url": {"url": "https://example.org/a.png"}}'
      - expr: 'body.question'
`)
	result := n.process(jsonEvent(t, `{"history": [{"role": "user", "content": "Hi"}, {"role": "assistant", "content": "Hello."}], "question": "And now?"}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	r := svc.last(t)
	messages := r.body["messages"].([]any)
	require.Len(t, messages, 4)
	assert.Equal(t, "Hi", content(t, r, 1))
	assert.Equal(t, "Hello.", content(t, r, 2))
	assert.Equal(t, []any{
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.org/a.png"}},
		map[string]any{"type": "text", "text": "And now?"},
	}, content(t, r, 3))

	for body, problem := range map[string]string{
		`{"history": "none", "question": "q"}`:            "must give a message",
		`{"history": [1], "question": "q"}`:               "not a message",
		`{"history": [], "question": 42}`:                 "a number has no form",
		`{"history": [], "question": null}`:               "null",
		`{"history": [{"role": "user", "content": [7]}]}`: "no such key",
	} {
		result := n.process(jsonEvent(t, body))
		assert.Equal(t, 422, result.GetStatus(), body)
		assert.Contains(t, string(result.GetBody()), problem, body)
	}
}

// The request of a caller passed on: the operator imposes the model, a
// request that asks for a stream is refused, and the caller's content is
// converted like any other.
func TestInputExpr(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`
model: imposed
input_expr: 'body'
params:
  temperature: 0.2
  max_tokens: 10
`)
	result := n.process(jsonEvent(t, `{"model": "chosen", "max_tokens": 99, "messages": [{"role": "user", "content": [{"type": "text", "text": "hi"}]}]}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, testdata(t, "chat-vllm.json"), string(result.GetBody()), "output: response is the document")
	r := svc.last(t)
	assert.Equal(t, "imposed", r.body["model"])
	assert.Equal(t, 99.0, r.body["max_tokens"], "the caller's field wins over params")
	assert.Equal(t, 0.2, r.body["temperature"], "params fill what the caller did not set")
	assert.Equal(t, []any{map[string]any{"type": "text", "text": "hi"}}, content(t, r, 0))

	calls := svc.calls()
	for _, stream := range []string{`true`, `"true"`, `"TRUE"`} {
		result = n.process(jsonEvent(t, `{"messages": [{"role": "user", "content": "hi"}], "stream": `+stream+`}`))
		assert.Equal(t, 400, result.GetStatus(), stream)
		assert.Contains(t, string(result.GetBody()), "streamed answer", stream)
	}
	result = n.process(jsonEvent(t, `["not", "a", "request"]`))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "as a map")
	result = n.process(jsonEvent(t, `{"prompt": "no messages"}`))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), `the request has no \"messages\"`)
	assert.Equal(t, calls, svc.calls())
}

// Structured output: the JSON in the answer, without its code fence; an
// answer that is not JSON, or has no text, is the service's failure.
func TestOutputJSON(t *testing.T) {
	ollama := newService(t, 200, testdata(t, "chat-ollama.json"))
	spec := `
model: m
messages: [{role: user, content: "Classify."}]
output: json
`
	n := nodeFor(t, "base_url: "+ollama.URL+spec)
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, `{"category": "billing", "urgent": false}`, string(result.GetBody()))
	assert.Equal(t, "application/json", result.GetContentType())

	prose := newService(t, 200, `{"model": "m", "choices": [{"message": {"content": "I think it is billing."}, "finish_reason": "length"}]}`)
	result = nodeFor(t, "base_url: "+prose.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "not JSON (finish_reason: length)")

	tools := newService(t, 200, testdata(t, "chat-openai-tools.json"))
	result = nodeFor(t, "base_url: "+tools.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "no text (finish_reason: tool_calls)")

	// With output: response the tool calls are in the document.
	result = nodeFor(t, "base_url: "+tools.URL+strings.Replace(spec, "output: json", "output_expr: 'body.choices[0].message.tool_calls[0].function.name'", 1)).
		process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "lookup", string(result.GetBody()))
	assert.Equal(t, "tool_calls", result.GetHeader(HeaderFinishReason))
}

func TestJSONOfAnswer(t *testing.T) {
	for text, want := range map[string]string{
		"```json\n{\"a\": 1}\n```": `{"a": 1}`,
		"```\n[1, 2]\n```":         `[1, 2]`,
		"```{\"a\": 1}```":         `{"a": 1}`,
		"  {\"a\": 1}  ":           `{"a": 1}`,
		"Here it is:\n```json\n{\"a\": 1}\n```\n\n**Explanation:** ...": `{"a": 1}`,
		"```python\nprint(1)\n```\nand\n```json\n{\"b\": 2}\n```":       `{"b": 2}`,
	} {
		got, ok := jsonOfAnswer(text)
		assert.True(t, ok, text)
		assert.Equal(t, want, got, text)
	}
	for _, text := range []string{"I think it is billing.", "```json\n{broken\n```", "```json\n{\"a\": 1}"} {
		_, ok := jsonOfAnswer(text)
		assert.False(t, ok, text)
	}
}

// output_expr reads the result: the text as text, even when it looks like
// JSON; the parts and origin of the event.
func TestOutputExpr(t *testing.T) {
	svc := newService(t, 200, `{"model": "m", "choices": [{"message": {"content": "[1, 2]"}, "finish_reason": "stop"}]}`)
	n := nodeFor(t, `
base_url: `+svc.URL+`
model: m
messages: [{role: user, content: "Count."}]
output: text
output_expr: '{"answer": body, "question": origin.fields.q, "model": headers["x-openai-model"]}'
`)
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, `{"answer": "[1, 2]", "question": "How many dogs?", "model": "m"}`, string(result.GetBody()))

	n = nodeFor(t, `
base_url: `+svc.URL+`
model: m
messages: [{role: user, content: "Count."}]
output_expr: 'body.missing'
`)
	result = n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "output_expr")
}

// output_part: the answer is stored next to the content of the event, which
// stays what it was (here, the picture).
func TestOutputPart(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, `
base_url: `+svc.URL+`
model: m
messages: [{role: user, content: [{expr: body}]}]
output: text
output_part: caption
`)
	picture := sampleJPEG(t, 16, 16)
	result := n.process(event(t, picture, "image/jpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, picture, result.GetBody())
	assert.Equal(t, "image/jpeg", result.GetContentType())
	caption := streams.NamedParts(result)["caption"]
	require.NotNil(t, caption)
	data, _ := caption.Bytes()
	assert.Equal(t, "Four dogs sit on the grass in front of a fence.", string(data))
	assert.Equal(t, "13", result.GetHeader(HeaderOutputTokens))
}

// The other operations: their path, their fields, and their documents.
func TestOtherOperations(t *testing.T) {
	embeddings := newService(t, 200, testdata(t, "embeddings.json"))
	n := nodeFor(t, `
base_url: `+embeddings.URL+`/v1
operation: embeddings
model: all-minilm
param_exprs:
  input: 'body.documents.map(d, d.text)'
output_expr: 'body.data.map(d, d.embedding)'
`)
	result := n.process(jsonEvent(t, `{"documents": [{"text": "a"}, {"text": "b"}]}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	var vectors [][]float64
	require.NoError(t, json.Unmarshal(result.GetBody(), &vectors))
	require.Len(t, vectors, 2)
	assert.Len(t, vectors[0], 384)
	assert.Len(t, vectors[1], 384)
	r := embeddings.last(t)
	assert.Equal(t, "/v1/embeddings", r.path)
	assert.Equal(t, []any{"a", "b"}, r.body["input"])
	assert.NotContains(t, r.body, "messages")
	assert.Equal(t, "6", result.GetHeader(HeaderInputTokens))
	assert.Empty(t, result.GetHeader(HeaderOutputTokens), "embeddings have no output tokens")

	completion := newService(t, 200, testdata(t, "completion.json"))
	n = nodeFor(t, `
base_url: `+completion.URL+`
operation: completion
model: llm
params: {prompt: "Hello", max_tokens: 1}
output: text
`)
	result = n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, " world", string(result.GetBody()))
	assert.Equal(t, "length", result.GetHeader(HeaderFinishReason))
	assert.Equal(t, "/completions", completion.last(t).path)

	for operation, path := range map[string]string{
		"moderation":       "/moderations",
		"rerank":           "/rerank",
		"image_generation": "/images/generations",
	} {
		svc := newService(t, 200, `{"results": []}`)
		n := nodeFor(t, `
base_url: `+svc.URL+`
operation: `+operation+`
model: m
params: {input: "x", query: "q", documents: ["a"], prompt: "p"}
`)
		result := n.process(jsonEvent(t, `{}`))
		require.Equal(t, 200, result.GetStatus(), operation)
		assert.Equal(t, path, svc.last(t).path, operation)
	}
}

// A typed value outside a message is what it is in any JSON result: an
// image a base64 string.
func TestTypedValuesOutsideMessages(t *testing.T) {
	svc := newService(t, 200, `{"data": []}`)
	n := nodeFor(t, `
base_url: `+svc.URL+`
operation: image_generation
param_exprs:
  prompt: '"A dog like this one"'
  image: 'body'
`)
	picture := sampleJPEG(t, 8, 8)
	result := n.process(event(t, picture, "image/jpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, base64.StdEncoding.EncodeToString(picture), svc.last(t).body["image"])
}

// The error of the service reaches the caller as it gave it; 429 is retried,
// when the service says when.
func TestServiceErrors(t *testing.T) {
	svc := newService(t, 400, testdata(t, "error-400.json"))
	n := nodeFor(t, "base_url: "+svc.URL+"\nmodel: nope\nmessages: [{role: user, content: hi}]\n")
	result := n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 400, result.GetStatus())
	assert.JSONEq(t, testdata(t, "error-400.json"), string(streams.ErrorBody(result)))

	var mu sync.Mutex
	attempts := 0
	limited := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		first := attempts == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error": {"message": "slow down"}}`)
			return
		}
		_, _ = io.WriteString(w, testdata(t, "chat-vllm.json"))
	}))
	defer limited.Close()
	n = nodeFor(t, "base_url: "+limited.URL+"\nmodel: m\nmax_retries: 1\nmessages: [{role: user, content: hi}]\noutput: text\n")
	result = n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, 2, attempts)

	notJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html>proxy login</html>")
	}))
	defer notJSON.Close()
	result = nodeFor(t, "base_url: "+notJSON.URL+"\nmodel: m\nmessages: [{role: user, content: hi}]\n").process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "did not answer with a JSON object (text/html")
}

// The key does not appear in the log of a retry, in the error of a failed
// call, or in the description of the node.
func TestTheKeyIsNotDisclosed(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	const key = "sk-very-secret-0123456789"
	failing := newService(t, 503, `{"error": {"message": "overloaded"}}`)
	n := nodeFor(t, "base_url: "+failing.URL+"\napi_key: "+key+"\nmodel: m\nmax_retries: 1\nretry_backoff_ms: 1\nmessages: [{role: user, content: hi}]\n")
	result := n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 503, result.GetStatus())

	unreachable := httptest.NewServer(http.NotFoundHandler())
	address := unreachable.URL
	unreachable.Close()
	n = nodeFor(t, "base_url: "+address+"\napi_key: "+key+"\nmodel: m\nmax_retries: 1\nretry_backoff_ms: 1\nmessages: [{role: user, content: hi}]\n")
	result = n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())

	assert.Contains(t, logs.String(), "retrying", "the retries were logged")
	assert.NotContains(t, logs.String(), key)
	assert.NotContains(t, string(result.GetBody()), key)

	// A placeholder left as the key is refused at start-up, without quoting it.
	_, err := parseConfiguration(specOf(t, "base_url: http://x\napi_key: ${OPENAI_KEY}\nmodel: m\nmessages: [{role: user, content: hi}]\n"))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "OPENAI_KEY")
}

// forward_headers names the headers of the caller that reach the service.
func TestForwardHeaders(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	n := nodeFor(t, "base_url: "+svc.URL+"\nmodel: m\nforward_headers: [Cookie]\nmessages: [{role: user, content: hi}]\n")
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus())
	r := svc.last(t)
	assert.Equal(t, "session=1", r.headers.Get("Cookie"))
	assert.Empty(t, r.headers.Get("Authorization"), "the caller's credentials are not forwarded")
}

// Error events go around the node; the node works as a flow of a graph, and
// counts the tokens of its calls.
func TestFlowAndMetrics(t *testing.T) {
	svc := newService(t, 200, testdata(t, "chat-vllm.json"))
	spec := &model.NodeConfig{Kind: Kind, NodeName: "metered", Spec: specOf(t, "base_url: "+svc.URL+"\nmodel: m\nmessages: [{role: user, content: hi}]\noutput: text\nnum_instances: 2\n")}
	factory, err := (&Processor{}).NewFactory(spec)
	require.NoError(t, err)
	defer factory.Close()
	f, err := factory.NewFlow(context.Background())
	require.NoError(t, err)

	before := inputTokens(t, "metered")

	upstreamError := streams.NewErrorEvent(context.Background(), assert.AnError, 500)
	go func() {
		f.In() <- jsonEvent(t, `{}`)
		f.In() <- upstreamError
		close(f.In())
	}()
	var results []streams.Event
	timeout := time.After(10 * time.Second)
	for done := false; !done; {
		select {
		case element, ok := <-f.Out():
			if !ok {
				done = true
				break
			}
			results = append(results, element.(streams.Event))
		case <-timeout:
			t.Fatal("the flow did not finish")
		}
	}
	require.Len(t, results, 2)
	statuses := []int{results[0].GetStatus(), results[1].GetStatus()}
	assert.ElementsMatch(t, []int{200, 500}, statuses)
	assert.Equal(t, 1, svc.calls(), "the error event was not sent")
	assert.Equal(t, before+312, inputTokens(t, "metered"))
}

// inputTokens reads servicegraph_openai_tokens_total for the input tokens of
// a node.
func inputTokens(t *testing.T, node string) float64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "servicegraph_openai_tokens_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["node"] == node && labels["type"] == "input" {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

// What the node refuses at start-up.
func TestConfigurationErrors(t *testing.T) {
	base := "base_url: http://model:8000/v1\n"
	chat := "model: m\nmessages: [{role: user, content: hi}]\n"
	for spec, problem := range map[string]string{
		"model: m\n":                              "base_url is required",
		"base_url: model:8000\n" + chat:           "http or https",
		base + "operation: assistants\n" + chat:   `unknown operation "assistants"`,
		base + "operation: responses\nmodel: m\n": `needs "input": set it in messages`,
		base + "operation: responses\nmodel: m\nparams: {input: x}\nmessages: [{role: user, content: hi}]\n": `"input" is set both by messages`,
		base + chat + "output: tensor\n":                                                       "only the embeddings operation gives a tensor",
		base + chat + "tensor_name: x\n":                                                       "tensor_name is the name of the tensor",
		base + chat + "max_tokens_per_minute: -1\n":                                            "max_tokens_per_minute must not be negative",
		base + "operation: transcription\nmodel: m\n":                                          `needs "file"`,
		base + "operation: speech\nmodel: m\nparams: {input: x}\n":                             `needs "voice"`,
		base + "operation: speech\nmodel: m\nparams: {input: x, voice: v}\noutput: text\n":     "is not text",
		base + "operation: transcription\nmodel: m\nparam_exprs: {file: body}\noutput: json\n": "not written by a model",
		base + "model: m\n": `needs "messages"`,
		base + "messages: [{role: user, content: hi}]\n":                                                      `needs "model"`,
		base + "operation: embeddings\nmodel: m\n":                                                            `needs "input"`,
		base + chat + "params: {model: other}\n":                                                              `"model" is set both`,
		base + chat + "params: {stream: true}\n":                                                              `"stream" cannot be set`,
		base + chat + "param_exprs: {stream_options: 'x'}\n":                                                  `"stream_options" cannot be set`,
		base + chat + "params: {seed: 1}\nparam_exprs: {seed: '1'}\n":                                         `"seed" is in both`,
		base + chat + "param_exprs: {messages: 'body'}\n":                                                     `"messages" is set both by messages`,
		base + "operation: embeddings\nmodel: m\nparams: {input: x}\nmessages: [{role: user, content: hi}]\n": "takes no messages",
		base + "operation: embeddings\nmodel: m\nparams: {input: x}\noutput: text\n":                          "is not text",
		base + chat + "output: yaml\n":                                                                        "output must be",
		base + chat + "image_detail: max\n":                                                                   "image_detail",
		base + chat + "max_media_items: -1\n":                                                                 "max_media_items",
		base + chat + "path: chat\n":                                                                          `path must start with "/"`,
		base + "operation: embeddings\nmodel: m\nparams: {input: x}\nstream: true\n":                          "only chat and completion",
		base + chat + "output_expr: 'body.'\n":                                                                "invalid output_expr",
		base + chat + "param_exprs: {user: 'body.'}\n":                                                        "invalid param_exprs.user",
		base + "model: m\nmessages: [hello]\n":                                                                "messages[0]: a message is a map",
		base + "model: m\nmessages: [{content: hi}]\n":                                                        "messages[0]: role is required",
		base + "model: m\nmessages: [{role: user}]\n":                                                         "content is required",
		base + "model: m\nmessages: [{role: user, content: hi, name: x}]\n":                                   `unknown key "name"`,
		base + "model: m\nmessages: [{expr: body, role: user}]\n":                                             "no other key",
		base + "model: m\nmessages: [{role: user, content: []}]\n":                                            "content is empty",
		base + "model: m\nmessages: [{role: user, content: [{image: body}]}]\n":                               `unknown key "image"`,
		base + "model: m\nmessages: [{role: user, content: [{text: a, expr: b}]}]\n":                          "one key",
		base + "model: m\nmessages: [{role: user, content: [{expr: 'body.'}]}]\n":                             "content[0]: invalid expr",
	} {
		_, err := parseConfiguration(specOf(t, spec))
		if assert.Error(t, err, spec) {
			assert.Contains(t, err.Error(), problem, spec)
		}
	}

	// input_expr: the required fields come with the event.
	_, err := parseConfiguration(specOf(t, base+"input_expr: body\n"))
	assert.NoError(t, err)
	// A placeholder with an empty default is expanded before the spec is
	// read: no key.
	conf, err := parseConfiguration(specOf(t, base+chat+"api_key: ''\n"))
	require.NoError(t, err)
	assert.Equal(t, "http://model:8000/v1/chat/completions", conf.endpoint)
	assert.Equal(t, defaultTimeout, conf.Timeout)
	assert.Equal(t, []int{429, 500, 502, 503, 504}, conf.RetryOn)
	assert.Equal(t, defaultMaxMediaItems, conf.MaxMediaItems)
}

// A redirect to another host is not followed: the configured headers (an
// api-key) and the prompt are not sent there. A redirect on the same host
// is followed.
func TestRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, testdata(t, "chat-vllm.json"))
	}))
	defer other.Close()
	var redirector *httptest.Server
	redirector = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/away/chat/completions":
			http.Redirect(w, r, other.URL+"/v1/chat/completions", http.StatusTemporaryRedirect)
		case "/moved/chat/completions":
			http.Redirect(w, r, redirector.URL+"/v1/chat/completions", http.StatusPermanentRedirect)
		case "/choices/chat/completions":
			// A 3xx Go does not follow, on the same host.
			w.Header().Set("Location", "/v1/chat/completions")
			w.WriteHeader(http.StatusMultipleChoices)
		case "/nowhere/chat/completions":
			w.WriteHeader(http.StatusFound) // no Location
		case "/v1/chat/completions":
			data, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(data), `"messages"`) || r.Header.Get("Api-Key") != "secret-key" {
				http.Error(w, `{"error": {"message": "the body or the key did not follow"}}`, http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, testdata(t, "chat-vllm.json"))
		}
	}))
	defer redirector.Close()
	spec := "\nmodel: m\nheaders: {api-key: secret-key}\nmessages: [{role: user, content: hi}]\noutput: text\n"

	for _, stream := range []string{"", "stream: true\n"} {
		result := nodeFor(t, "base_url: "+redirector.URL+"/away"+spec+stream).process(jsonEvent(t, `{}`))
		assert.Equal(t, 502, result.GetStatus(), stream)
		assert.Contains(t, string(result.GetBody()), "redirected the request to "+other.URL)
		assert.Equal(t, int32(0), elsewhere.Load(), "nothing was sent to the other host")
	}

	result := nodeFor(t, "base_url: "+redirector.URL+"/moved"+spec).process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Four dogs sit on the grass in front of a fence.", string(result.GetBody()))

	// Other 3xx that were not followed are not said to go to another host.
	result = nodeFor(t, "base_url: "+redirector.URL+"/choices"+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "answered with status 300, a redirect that was not followed (location: /v1/chat/completions)")
	assert.NotContains(t, string(result.GetBody()), "another host")
	result = nodeFor(t, "base_url: "+redirector.URL+"/nowhere"+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "answered with status 302, a redirect that was not followed (location: not given)")
}

// An error text is cut at the boundary of a character.
func TestAbbreviateKeepsCharactersWhole(t *testing.T) {
	text := strings.Repeat("a", 199) + "éé" + strings.Repeat("b", 50)
	short := abbreviate(text)
	assert.True(t, utf8.ValidString(short), "%q", short[190:])
	assert.Equal(t, strings.Repeat("a", 199)+"...", short)
	assert.Equal(t, "short text", abbreviate("short   text"))
}

// A key of a few characters is not looked for: it would replace ordinary
// words.
func TestRedact(t *testing.T) {
	assert.Equal(t, "dial tcp: connection refused", redact("dial tcp: connection refused", "x"))
	assert.Equal(t, "Bearer [api key] refused", redact("Bearer sk-0123456789 refused", "sk-0123456789"))
	assert.Equal(t, "unchanged", redact("unchanged", ""))
}
