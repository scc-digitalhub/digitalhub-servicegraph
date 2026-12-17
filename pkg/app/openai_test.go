// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openaiclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chatService stands in for an OpenAI-compatible server: it answers every
// chat request with the text answer gives for it, and records the requests.
func chatService(t *testing.T, answer func(request map[string]any) string) (*httptest.Server, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var request map[string]any
		if r.URL.Path != "/v1/chat/completions" || json.Unmarshal(data, &request) != nil {
			http.Error(w, `{"error": {"message": "bad request"}}`, http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, request)
		mu.Unlock()
		text, _ := json.Marshal(answer(request))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"model": "vlm", "choices": [{"index": 0, "message": {"role": "assistant", "content": %s}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 100, "completion_tokens": 3, "total_tokens": 103}}`, text)
	}))
	t.Cleanup(server.Close)
	return server, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), requests...)
	}
}

func openaiNode(indent, name, spec string) string {
	pad := strings.Repeat(" ", len(indent))
	out := fmt.Sprintf("%stype: service\n%sname: %s\n%sconfig:\n%s  kind: openai\n%s  spec:\n", indent, pad, name, pad, pad, pad)
	for _, line := range strings.Split(strings.TrimRight(spec, "\n"), "\n") {
		out += pad + "    " + line + "\n"
	}
	return out
}

// The caller sends a picture and the detections; the graph crops each
// detection and asks a vision model about every crop, in a foreach, then
// puts the answers back on the detections. The picture reaches the model as
// a data URL, and nothing of the caller is forwarded.
func TestOpenAINodePerCropInAGraph(t *testing.T) {
	model, requests := chatService(t, func(request map[string]any) string {
		messages := request["messages"].([]any)
		parts := messages[0].(map[string]any)["content"].([]any)
		url := parts[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
		if !strings.HasPrefix(url, "data:image/jpeg;base64,") {
			return "not a picture"
		}
		return "beagle"
	})
	picture := sampleJPEG(t, 80, 60)
	detections := `[{"label": "dog", "box": [4, 6, 44, 36]}, {"label": "dog", "box": [40, 20, 79, 59]}]`

	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep", "parts:\n  dogs: 'json.parse(origin.headers[\"x-detections\"]).orValue([])'\n") +
		mediaNode("  - ", "crop", "ops:\n  - crop:\n      boxes: 'parts.dogs.map(d, d.box)'\noutput_part: crops\n") +
		"  - type: foreach\n    name: per-dog\n    config:\n      spec:\n        items: 'parts.crops'\n    nodes:\n" +
		openaiNode("      - ", "breed", "base_url: "+model.URL+"/v1\nmodel: vlm\nnum_instances: 2\n"+
			"messages:\n  - role: user\n    content:\n      - text: 'What breed is this dog?'\n      - expr: 'body'\noutput: text\n") +
		transformNode("  - ", "relabel", "expr: '{\"detections\": zip(parts.dogs, body).map(p, merge(p[0], {\"breed\": p[1]}))}'\n")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, string(picture), map[string]string{
		"Content-Type": "image/jpeg", "X-Detections": detections, "Authorization": "Bearer caller",
	})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"detections": [
		{"label": "dog", "box": [4, 6, 44, 36], "breed": "beagle"},
		{"label": "dog", "box": [40, 20, 79, 59], "breed": "beagle"}]}`, r.body)
	assert.Len(t, requests(), 2, "one call per crop")
}

// A failure of the service reaches the caller with its status and its error
// object, as for any service node.
func TestOpenAINodeErrorReachesTheCaller(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error": {"message": "The model does not exist.", "type": "NotFoundError"}}`)
	}))
	defer server.Close()
	port := startYAML(t, syncGraph(openaiNode("  ", "ask",
		"base_url: "+server.URL+"\nmodel: nope\nmessages: [{role: user, content: [{expr: body.question}]}]\noutput: text\n")))
	r := postTo(t, port, `{"question": "hi"}`, jsonHeader)
	assert.Equal(t, http.StatusNotFound, r.status)
	assert.JSONEq(t, `{"error": {"message": "The model does not exist.", "type": "NotFoundError"}}`, r.body)
}
