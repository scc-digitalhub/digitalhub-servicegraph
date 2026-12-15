// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// foreachNode renders a foreach node with the given spec lines and body (the
// YAML of its child nodes, written at the indentation of top-level nodes).
func foreachNode(name, spec, body string) string {
	out := "  - type: foreach\n    name: " + name + "\n    config:\n      spec:\n"
	for _, line := range strings.Split(strings.TrimRight(spec, "\n"), "\n") {
		out += "        " + line + "\n"
	}
	return out + "    nodes:\n" + "  " + strings.ReplaceAll(strings.TrimRight(body, "\n"), "\n", "\n  ") + "\n"
}

// A classifier that takes one picture per request: the graph crops the
// detections, calls it once per crop, in parallel, and puts the labels back
// on the detections. The caller sends one request and gets one reply.
func TestForEach_OneServiceCallPerCrop(t *testing.T) {
	picture := sampleJPEG(t, 80, 60)
	detector := jsonService(`{"detections": [
		{"label": "dog", "box": [0, 0, 40, 30]},
		{"label": "dog", "box": [40, 0, 80, 20]},
		{"label": "dog", "box": [10, 30, 30, 60]}]}`)
	defer detector.Close()

	var mu sync.Mutex
	var calls []string
	classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		crop, err := jpeg.Decode(bytes.NewReader(body))
		if err != nil {
			http.Error(w, "not a picture", http.StatusBadRequest)
			return
		}
		// The later crops answer sooner: the results arrive out of order.
		time.Sleep(time.Duration(60-crop.Bounds().Dy()) * time.Millisecond)
		mu.Lock()
		calls = append(calls, r.Header.Get(streams.EventIDHeader))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"breed": "breed-%dx%d"}`, crop.Bounds().Dx(), crop.Bounds().Dy())
	}))
	defer classifier.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep-image", "parts:\n  image: 'body'\n") +
		httpNode("  - ", "detect", detector.URL, "") +
		transformNode("  - ", "keep-detections", "parts:\n  detections: 'body.detections'\n") +
		mediaNode("  - ", "crop", "input: 'parts.image'\nops:\n  - crop:\n      boxes: 'body.detections.map(d, d.box)'\noutput_part: crops\n") +
		foreachNode("per-crop", "items: 'parts.crops'\n",
			httpNode("  - ", "classify", classifier.URL, "num_instances: 4\n")+
				transformNode("  - ", "tag", "expr: 'merge(body, {\"item\": parts.foreach.index, \"of\": parts.foreach.count})'\n")) +
		transformNode("  - ", "relabel", "expr: 'zip(parts.detections, body).map(p, merge(p[0], {\"label\": p[1].breed, \"item\": p[1].item}))'\n")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, string(picture), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `[
		{"label": "breed-40x30", "box": [0, 0, 40, 30], "item": 0},
		{"label": "breed-40x20", "box": [40, 0, 80, 20], "item": 1},
		{"label": "breed-20x30", "box": [10, 30, 30, 60], "item": 2}]`, r.body)

	// The service was called once per crop, and each call carried the ID of
	// its element: the event's ID, and the index of the element.
	eventID := r.header.Get(streams.EventIDHeader)
	require.NotEmpty(t, eventID)
	mu.Lock()
	sort.Strings(calls)
	assert.Equal(t, []string{eventID + "#0", eventID + "#1", eventID + "#2"}, calls)
	mu.Unlock()

	// A picture without detections: the body is not run, the list is empty.
	empty := jsonService(`{"detections": []}`)
	defer empty.Close()
	port = startYAML(t, syncGraph(strings.Replace(flowYAML, detector.URL, empty.URL, 1)))
	r = postTo(t, port, string(picture), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `[]`, r.body)
}

// What happens to the event when the processing of an element fails.
func TestForEach_ElementFailure(t *testing.T) {
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "bad") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error": "cannot process %s"}`, strings.Trim(string(body), `"`))
			return
		}
		fmt.Fprintf(w, `{"seen": %s}`, body)
	}))
	defer service.Close()
	graph := func(spec string) string {
		return syncGraph("  type: sequence\n  nodes:\n" +
			foreachNode("each", "items: 'body.items'\n"+spec, httpNode("  - ", "service", service.URL, "num_instances: 3\n")))
	}

	// fail_fast, the default: the caller gets the error of the element, with
	// its status.
	port := startYAML(t, graph(""))
	r := postTo(t, port, `{"items": ["a", "bad", "c"]}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.JSONEq(t, `{"error": "cannot process bad"}`, r.body)
	r = postTo(t, port, `{"items": ["a", "b"]}`, jsonHeader)
	assert.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `[{"seen": "a"}, {"seen": "b"}]`, r.body)

	// partial: null in the place of the failed element; all failed, an error.
	port = startYAML(t, graph("on_error: partial\n"))
	r = postTo(t, port, `{"items": ["a", "bad", "c"]}`, jsonHeader)
	assert.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `[{"seen": "a"}, null, {"seen": "c"}]`, r.body)
	r = postTo(t, port, `{"items": ["bad", "bad"]}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)

	// A list that cannot be read is an error of the event.
	r = postTo(t, port, `{"things": []}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `foreach \"each\": items`)
}

// On a long-lived flow with many events at once, an ensemble inside the body
// and workers that answer in any order, every event gets the results of its
// own elements, in their order.
func TestForEach_AsyncFlowDoesNotMixEvents(t *testing.T) {
	slow := echoJSON(func() time.Duration { return time.Duration(rand.Intn(20)) * time.Millisecond })
	defer slow.Close()
	fast := echoJSON(nil)
	defer fast.Close()

	ensemble := "  - type: ensemble\n    config:\n      spec:\n        merge_mode: expr\n        expr: '{\"a\": results[0], \"b\": results[1]}'\n    nodes:\n" +
		httpNode("    - ", "slow", slow.URL, "num_instances: 4\n") + httpNode("    - ", "fast", fast.URL, "")
	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: capture\n  spec:\n    id: foreach-mixing\nflow:\n" +
		"  type: sequence\n  nodes:\n" + foreachNode("each", "items: 'body.items'\n", ensemble)
	port := startYAML(t, y)

	const n = 40
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			items := make([]string, i%5)
			for j := range items {
				items[j] = fmt.Sprint(i*10 + j)
			}
			postTo(t, port, `{"items": [`+strings.Join(items, ",")+`]}`, jsonHeader)
		}(i)
	}
	wg.Wait()
	require.Eventually(t, func() bool { return len(captured("foreach-mixing")) == n }, 15*time.Second, 20*time.Millisecond,
		"expected %d gathered outputs", n)

	seen := map[int]bool{}
	empties := 0
	for _, item := range captured("foreach-mixing") {
		var results []struct{ A, B int }
		require.NoError(t, json.Unmarshal([]byte(item), &results), item)
		if len(results) == 0 {
			empties++
			continue
		}
		event := results[0].A / 10
		require.Len(t, results, event%5, item)
		for j, result := range results {
			assert.Equal(t, event*10+j, result.A, "an element of another event, or out of order: %s", item)
			assert.Equal(t, result.A, result.B, "the ensemble joined two different elements: %s", item)
		}
		seen[event] = true
	}
	assert.Equal(t, n/5, empties, "the events without elements")
	assert.Len(t, seen, n-n/5, "every event with elements must appear exactly once")
}

func TestForEach_Validation(t *testing.T) {
	newApp := func(flowYAML string, output bool) error {
		y := "input:\n  kind: http\n  spec:\n    port: 0\n"
		if output {
			y += "output:\n  kind: ignore\n"
		}
		reader, err := model.NewReader()
		require.NoError(t, err)
		graph, err := reader.ReadYAML(strings.NewReader(y + "flow:\n  type: sequence\n  nodes:\n" + flowYAML))
		require.NoError(t, err)
		_, err = NewApp(*graph)
		return err
	}
	service := httpNode("  - ", "service", "http://example.com", "")
	tests := []struct {
		name string
		flow string
		want string
	}{
		{"no items", foreachNode("each", "on_error: partial\n", service), "must have items"},
		{"invalid items", foreachNode("each", "items: 'body.'\n", service), "invalid items"},
		{"unknown key", foreachNode("each", "items: 'body'\nmerge: 'x'\n", service), "invalid foreach node spec"},
		{"no body", "  - type: foreach\n    name: each\n    config:\n      spec:\n        items: 'body'\n", "must have child nodes"},
		{"a WebSocket node in the body", foreachNode("each", "items: 'body'\n",
			"  - type: service\n    name: ws\n    config:\n      kind: websocket\n      spec:\n        url: ws://example.com\n        msg_type: 1\n"),
			"contains a WebSocket node"},
		{"a node that drops events in the body", foreachNode("each", "items: 'parts.chunks'\n",
			mediaNode("  - ", "speech", "ops:\n  - vad\n")), "may drop events"},
		{"a queue that drops events in the body", foreachNode("each", "items: 'body'\n",
			strings.Replace(service, "    name: service\n", "    name: service\n    queue:\n      size: 4\n      overflow: drop_newest\n", 1)),
			"cannot drop events"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newApp(tt.flow, true)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
	// A foreach answers every event: it is fine in a graph that replies to
	// its caller, with a queue in front of it, and inside another foreach.
	require.NoError(t, newApp(foreachNode("each", "items: 'body'\n", service), false))
	require.NoError(t, newApp(strings.Replace(foreachNode("each", "items: 'body'\n", service),
		"    name: each\n", "    name: each\n    queue:\n      size: 4\n      overflow: drop_oldest\n", 1), true))
	require.NoError(t, newApp(foreachNode("rows", "items: 'body'\n", foreachNode("cells", "items: 'body'\n", service)), false))
}
