// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// streamer stands in for a server that streams: it checks that the request
// asks for a stream and answers with the events of body, one write per
// event, waiting pause between them.
func streamer(t *testing.T, body string, pause time.Duration) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		data, _ := io.ReadAll(r.Body)
		var request map[string]any
		require.NoError(t, json.Unmarshal(data, &request))
		assert.Equal(t, true, request["stream"])
		assert.Equal(t, map[string]any{"include_usage": true}, request["stream_options"])
		assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for _, event := range strings.SplitAfter(body, "\n\n") {
			if event == "" {
				continue
			}
			if _, err := io.WriteString(w, event); err != nil {
				return
			}
			flusher.Flush()
			select {
			case <-time.After(pause):
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

// essentials is what a streamed answer must have in common with the same
// answer given without streaming: the model, and per choice its text, tool
// calls, reasoning and finish reason, and the token counts. The ID and the
// time differ between two calls; fields a server adds only to one of the two
// forms (vLLM's prompt_logprobs, an empty tool_calls) say nothing of the
// answer.
func essentials(t *testing.T, document []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal(document, &doc))
	out := map[string]any{"model": doc["model"], "object": doc["object"]}
	var choices []any
	for _, element := range doc["choices"].([]any) {
		choice := element.(map[string]any)
		kept := map[string]any{"index": choice["index"], "finish_reason": choice["finish_reason"], "text": choice["text"]}
		if message, ok := choice["message"].(map[string]any); ok {
			calls := message["tool_calls"]
			if list, ok := calls.([]any); ok && len(list) == 0 {
				calls = nil
			}
			kept["message"] = map[string]any{
				"role": message["role"], "content": message["content"],
				"tool_calls": calls, "reasoning_content": message["reasoning_content"],
			}
		}
		choices = append(choices, kept)
	}
	out["choices"] = choices
	if usage, ok := doc["usage"].(map[string]any); ok {
		out["usage"] = map[string]any{
			"prompt_tokens": usage["prompt_tokens"], "completion_tokens": usage["completion_tokens"], "total_tokens": usage["total_tokens"],
		}
	}
	return out
}

// A stream recorded from, or written for, each of the three servers
// assembles into the document the same server gives without streaming.
func TestStreamsAssembleIntoTheDocument(t *testing.T) {
	for _, c := range []struct {
		name, stream, document, spec string
	}{
		{"ollama chat (recorded)", "chat-ollama-stream.txt", "chat-ollama-nostream.json", "messages: [{role: user, content: hi}]\n"},
		{"ollama completion (recorded)", "completion-ollama-stream.txt", "completion-ollama-nostream.json", "operation: completion\nparams: {prompt: hi}\n"},
		{"vllm reasoning (written)", "chat-vllm-stream.txt", "chat-vllm-reasoning.json", "messages: [{role: user, content: hi}]\n"},
		{"openai tool call (written)", "chat-openai-tools-stream.txt", "chat-openai-tools.json", "messages: [{role: user, content: hi}]\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, _ := streamer(t, testdata(t, c.stream), 0)
			n := nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\n"+c.spec)
			result := n.process(jsonEvent(t, `{}`))
			require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
			assert.Equal(t, "application/json", result.GetContentType())
			assert.Equal(t, essentials(t, []byte(testdata(t, c.document))), essentials(t, result.GetBody()))
		})
	}
}

// The usage, finish reason and model of the assembled answer reach the
// headers, the text output and the metrics, as without a stream; the time
// to the first piece is measured.
func TestStreamedTextAndMetrics(t *testing.T) {
	server, _ := streamer(t, testdata(t, "chat-ollama-stream.txt"), 0)
	n := newNodeFor(t, "streamed", "base_url: "+server.URL+"\nmodel: m\nstream: true\nmessages: [{role: user, content: hi}]\noutput: text\n")
	before := inputTokens(t, "streamed")
	firstBefore := firstTokens(t, "streamed")
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	var expected map[string]any
	require.NoError(t, json.Unmarshal([]byte(testdata(t, "chat-ollama-nostream.json")), &expected))
	text, _ := chatText(expected)
	assert.Equal(t, text, string(result.GetBody()))
	assert.Equal(t, "length", result.GetHeader(HeaderFinishReason))
	assert.Equal(t, "19", result.GetHeader(HeaderInputTokens))
	assert.Equal(t, "40", result.GetHeader(HeaderOutputTokens))
	assert.Equal(t, before+19, inputTokens(t, "streamed"))
	assert.Equal(t, firstBefore+1, firstTokens(t, "streamed"), "the time to the first piece is measured once")
}

// The timeout bounds the silence between two pieces, not the whole answer.
func TestStreamTimeoutIsTheSilenceBetweenPieces(t *testing.T) {
	// Twelve pieces 150 ms apart: almost two seconds, with a timeout of one.
	var events strings.Builder
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&events, "data: {\"model\": \"m\", \"choices\": [{\"index\": 0, \"delta\": {\"content\": \"%d \"}}]}\n\n", i)
	}
	events.WriteString("data: {\"model\": \"m\", \"choices\": [{\"index\": 0, \"delta\": {}, \"finish_reason\": \"stop\"}]}\n\ndata: [DONE]\n\n")
	server, _ := streamer(t, events.String(), 150*time.Millisecond)
	n := nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\ntimeout: 1\nmessages: [{role: user, content: hi}]\noutput: text\n")
	started := time.Now()
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "0 1 2 3 4 5 6 7 8 9 10 11 ", string(result.GetBody()))
	assert.Greater(t, time.Since(started), time.Second, "the whole answer took longer than the timeout")

	// A service that goes silent for longer than the timeout fails the
	// event with 504, and is not waited for further.
	server, _ = streamer(t, "data: {\"choices\": [{\"index\": 0, \"delta\": {\"content\": \"a\"}}]}\n\n"+
		"data: {\"choices\": [{\"index\": 0, \"delta\": {\"content\": \"b\"}}]}\n\ndata: [DONE]\n\n", 3*time.Second)
	n = nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\ntimeout: 1\nmessages: [{role: user, content: hi}]\n")
	started = time.Now()
	result = n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 504, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "sent no part of the answer for 1 s")
	assert.Less(t, time.Since(started), 2500*time.Millisecond)
}

// A stream that ends before [DONE], or breaks, fails the event with 502, and
// is not retried; an error the service reports in the stream is a 502 with
// its message.
func TestBrokenStreams(t *testing.T) {
	piece := "data: {\"choices\": [{\"index\": 0, \"delta\": {\"content\": \"a\"}}]}\n\n"
	spec := "\nmodel: m\nstream: true\nmax_retries: 3\nretry_backoff_ms: 1\nmessages: [{role: user, content: hi}]\n"

	server, calls := streamer(t, piece+piece, 0)
	result := nodeFor(t, "base_url: "+server.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "cut short after 2 pieces")
	assert.Equal(t, int32(1), calls.Load(), "a stream that began is not retried")

	server, _ = streamer(t, piece+"data: {\"error\": {\"message\": \"out of memory\", \"type\": \"InternalServerError\"}}\n\n", 0)
	result = nodeFor(t, "base_url: "+server.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "reported an error in the stream: out of memory")

	server, _ = streamer(t, piece+"data: not json\n\n", 0)
	result = nodeFor(t, "base_url: "+server.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "not a JSON object")

	// The connection is closed in the middle of an event.
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, piece+"data: {\"choi")
		w.(http.Flusher).Flush()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	defer broken.Close()
	result = nodeFor(t, "base_url: "+broken.URL+spec).process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "after 1 pieces")
}

// Before the stream begins, the retries of the node apply; an answer that
// is not a stream (an error, or a server that does not stream) is read as
// it is.
func TestStreamRetriesAndAnswersThatAreNotStreams(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, testdata(t, "chat-ollama-stream.txt"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, testdata(t, "chat-vllm.json"))
		}
	}))
	defer server.Close()
	n := nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\nmax_retries: 1\nmessages: [{role: user, content: hi}]\noutput: text\n")
	result := n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, int32(2), calls.Load())
	assert.True(t, strings.HasPrefix(string(result.GetBody()), "Okay, here are three dog breeds"))

	result = n.process(jsonEvent(t, `{}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Four dogs sit on the grass in front of a fence.", string(result.GetBody()), "a server that did not stream")

	failing := newService(t, 400, testdata(t, "error-400.json"))
	result = nodeFor(t, "base_url: "+failing.URL+"\nmodel: m\nstream: true\nmessages: [{role: user, content: hi}]\n").process(jsonEvent(t, `{}`))
	assert.Equal(t, 400, result.GetStatus())
	assert.JSONEq(t, testdata(t, "error-400.json"), string(streams.ErrorBody(result)))
}

// A caller that goes away stops the generation: the request to the service
// is abandoned at once.
func TestStreamIsAbandonedWithItsCaller(t *testing.T) {
	gone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			if _, err := io.WriteString(w, "data: {\"choices\": [{\"index\": 0, \"delta\": {\"content\": \"a\"}}]}\n\n"); err != nil {
				break
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				close(gone)
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}))
	defer server.Close()
	n := nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\nmessages: [{role: user, content: hi}]\n")
	ctx, cancel := context.WithCancel(context.Background())
	ev, err := streams.NewGenericEvent(ctx, []byte(`{}`), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)
	time.AfterFunc(300*time.Millisecond, cancel)
	result := n.process(ev)
	assert.Equal(t, 499, result.GetStatus())
	select {
	case <-gone:
	case <-time.After(2 * time.Second):
		t.Fatal("the service went on generating for a caller that was gone")
	}
}

// A caller's request that asks for a stream is refused also when the node
// streams: the graph answers with one document either way.
func TestCallerStreamIsRefusedWhenTheNodeStreams(t *testing.T) {
	server, calls := streamer(t, testdata(t, "chat-ollama-stream.txt"), 0)
	n := nodeFor(t, "base_url: "+server.URL+"\nmodel: m\nstream: true\ninput_expr: body\n")
	result := n.process(jsonEvent(t, `{"messages": [{"role": "user", "content": "hi"}], "stream": true}`))
	assert.Equal(t, 400, result.GetStatus())
	assert.Equal(t, int32(0), calls.Load())

	result = n.process(jsonEvent(t, `{"messages": [{"role": "user", "content": "hi"}]}`))
	assert.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
}

func TestReadEvents(t *testing.T) {
	var got []string
	collect := func(data []byte) error { got = append(got, string(data)); return nil }
	err := readEvents(strings.NewReader(": comment\nevent: message\ndata: {\"a\":\ndata: 1}\nid: 3\n\ndata:x\r\n\r\ndata: [DONE]\n\ndata: after\n\n"), collect)
	require.NoError(t, err)
	assert.Equal(t, []string{"{\"a\":\n1}", "x"}, got, "joined data lines; CRLF; nothing after [DONE]")

	got = nil
	assert.ErrorIs(t, readEvents(strings.NewReader("data: 1\n\ndata: 2"), collect), errStreamCut)
	assert.Equal(t, []string{"1", "2"}, got, "an event at the end without a blank line is still read")
	assert.NoError(t, readEvents(strings.NewReader("data: [DONE]"), collect))
}

// newNodeFor is nodeFor with the metrics of a named node.
func newNodeFor(t *testing.T, name, text string) *node {
	t.Helper()
	conf, err := parseConfiguration(specOf(t, text))
	require.NoError(t, err)
	return newNode(conf, name, nil, metricsTokens(name))
}

func metricsTokens(name string) *metrics.Tokens { return metrics.ForTokens(name) }

// firstTokens reads the number of observations of
// servicegraph_openai_first_token_seconds for a node.
func firstTokens(t *testing.T, node string) uint64 {
	t.Helper()
	families, err := metrics.Registry.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != "servicegraph_openai_first_token_seconds" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "node" && label.GetValue() == node {
					return metric.GetHistogram().GetSampleCount()
				}
			}
		}
	}
	return 0
}
