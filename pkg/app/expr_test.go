// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/transform"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jsonService answers every request with the given JSON document.
func jsonService(body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	}))
}

// echoService answers every request with the body it received.
func echoService(calls *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		_, _ = io.Copy(w, r.Body)
	}))
}

// whenBranch renders a switch child: an HTTP node with a "when" expression.
func whenBranch(name, url, when string) string {
	node := httpNode("  - ", name, url, "")
	return strings.Replace(node, "    name: "+name+"\n", "    name: "+name+"\n    when: '"+when+"'\n", 1)
}

func transformNode(indent, name, extra string) string {
	pad := strings.Repeat(" ", len(indent))
	out := fmt.Sprintf("%stype: service\n%sname: %s\n%sconfig:\n%s  kind: transform\n%s  spec:\n", indent, pad, name, pad, pad, pad)
	for _, line := range strings.Split(strings.TrimRight(extra, "\n"), "\n") {
		out += pad + "    " + line + "\n"
	}
	return out
}

var jsonHeader = map[string]string{"Content-Type": "application/json"}

// A switch branch can state its condition as a CEL expression, next to
// branches that use JSONPath and a default branch.
func TestSwitch_WhenRoutesEvents(t *testing.T) {
	cats := namedService("cats", nil)
	defer cats.Close()
	big := namedService("big", nil)
	defer big.Close()
	dogs := namedService("dogs", nil)
	defer dogs.Close()
	fallback := namedService("fallback", nil)
	defer fallback.Close()

	flowYAML := "  type: switch\n  name: by-kind\n  nodes:\n" +
		whenBranch("cats", cats.URL, `has(body.kind) && body.kind == "cat"`) +
		whenBranch("big", big.URL, `body.?weight.orValue(0) > 50 || headers[?"x-size"].orValue("") == "big"`) +
		switchBranch("dogs", dogs.URL, `$.kind == "dog"`) +
		switchBranch("fallback", fallback.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	for _, tc := range []struct {
		body    string
		headers map[string]string
		want    string
	}{
		{`{"kind": "cat"}`, jsonHeader, "cats"},
		{`{"kind": "cat", "weight": 80}`, jsonHeader, "cats"}, // the first matching branch wins
		{`{"kind": "cow", "weight": 80}`, jsonHeader, "big"},
		{`{"kind": "bird"}`, map[string]string{"Content-Type": "application/json", "X-Size": "big"}, "big"},
		{`{"kind": "dog"}`, jsonHeader, "dogs"},
		{`{"kind": "bird"}`, jsonHeader, "fallback"},
		{`{"kind": "cat"}`, nil, "cats"}, // JSON sent without saying so
	} {
		r := postTo(t, port, tc.body, tc.headers)
		assert.Equal(t, http.StatusOK, r.status, tc.body)
		assert.Equal(t, tc.want, r.body, tc.body)
	}
}

// A "when" that cannot be evaluated fails the event: it is not sent to the
// default branch by mistake.
func TestSwitch_WhenFailureIsUnprocessable(t *testing.T) {
	var calls atomic.Int32
	cats := namedService("cats", &calls)
	defer cats.Close()
	fallback := namedService("fallback", &calls)
	defer fallback.Close()

	flowYAML := "  type: switch\n  name: by-kind\n  nodes:\n" +
		whenBranch("cats", cats.URL, `body.kind == "cat"`) +
		switchBranch("fallback", fallback.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{"type": "cat"}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `switch \"by-kind\": branch \"cats\": when`)
	assert.Contains(t, r.body, "no such key: kind")
	assert.Zero(t, calls.Load(), "no branch may process the event")

	r = postTo(t, port, `{"kind": "cat"}`, jsonHeader)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "cats", r.body)
}

// A switch without a name is named by its label in errors, not as "".
func TestSwitch_UnnamedSwitchIsNamedByItsLabel(t *testing.T) {
	cats := namedService("cats", nil)
	defer cats.Close()
	dogs := namedService("dogs", nil)
	defer dogs.Close()
	flowYAML := "  type: switch\n  nodes:\n" + whenBranch("cats", cats.URL, `body.kind == "cat"`) +
		whenBranch("dogs", dogs.URL, `has(body.kind) && body.kind == "dog"`)
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{"type": "cat"}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `switch \"switch-1\": branch \"cats\": when`)
	r = postTo(t, port, `{"kind": "bird"}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `switch \"switch-1\": the event matches no branch`)
}

func TestSwitch_WhenIsValidatedAtStartup(t *testing.T) {
	service := func(condition, when string) model.Node {
		return model.Node{Type: model.Service, Name: "b", Condition: condition, When: when,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}}
	}
	for _, tc := range []struct{ want, condition, when string }{
		{"has both a condition and a when", `$.a == 1`, `body.a == 1`},
		{"has an invalid when", "", `body.`},
		{"a condition must produce a boolean", "", `body.a + "x" + "y" == "" ? 1 : 2`},
	} {
		node := model.Node{Type: model.Switch, Name: "s", Nodes: []model.Node{service(tc.condition, tc.when), service("", "")}}
		err := validateNode(&node)
		require.Error(t, err, tc.want)
		assert.Contains(t, err.Error(), tc.want)
	}

	node := model.Node{Type: model.Switch, Nodes: []model.Node{service("", `body.a == 1`), service(`$.a == 2`, ""), service("", "")}}
	assert.NoError(t, validateNode(&node))
	node = model.Node{Type: model.Switch, Nodes: []model.Node{service("", `body.a == 1`), service("", ""), service("", "")}}
	err := validateNode(&node)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most one branch without a condition")
}

// The results of the branches of an ensemble can be merged by an expression.
func TestEnsemble_ExprMerge(t *testing.T) {
	first := jsonService(`{"label": "dog", "score": 0.9}`)
	defer first.Close()
	second := jsonService(`{"label": "cat", "score": 0.6}`)
	defer second.Close()

	flowYAML := "  type: ensemble\n  name: vote\n  config:\n    spec:\n      merge_mode: expr\n" +
		"      expr: |\n" +
		"        {\"labels\": results.map(r, r.label),\n" +
		"         \"best\": results.sortBy(r, r.score)[size(results) - 1].label,\n" +
		"         \"mean\": avg(results.map(r, r.score)),\n" +
		"         \"tenant\": origin.headers[\"x-tenant\"]}\n" +
		"  nodes:\n" + httpNode("  - ", "a", first.URL, "") + httpNode("  - ", "b", second.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{}`, map[string]string{"Content-Type": "application/json", "X-Tenant": "acme"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"labels": ["dog", "cat"], "best": "dog", "mean": 0.75, "tenant": "acme"}`, r.body)
	assert.Equal(t, "application/json", r.header.Get("Content-Type"))
}

// With the partial policy the result of a failed branch is null.
func TestEnsemble_ExprMergeOfPartialResults(t *testing.T) {
	ok := jsonService(`{"label": "dog"}`)
	defer ok.Close()
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	flowYAML := "  type: ensemble\n  config:\n    spec:\n      merge_mode: expr\n      on_error: partial\n" +
		"      expr: 'results.map(r, r == null ? \"none\" : r.label)'\n" +
		"  nodes:\n" + httpNode("  - ", "a", failing.URL, "retry_on: []\n") + httpNode("  - ", "b", ok.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{}`, jsonHeader)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `["none", "dog"]`, r.body)
}

func TestEnsemble_ExprMergeFailureIsUnprocessable(t *testing.T) {
	first := jsonService(`{"label": "dog"}`)
	defer first.Close()
	second := jsonService(`{"name": "cat"}`)
	defer second.Close()

	flowYAML := "  type: ensemble\n  config:\n    spec:\n      merge_mode: expr\n      expr: 'results.map(r, r.label)'\n" +
		"  nodes:\n" + httpNode("  - ", "a", first.URL, "") + httpNode("  - ", "b", second.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	// The message names the ensemble, by its label when it has no name.
	assert.Contains(t, r.body, `ensemble \"ensemble-1\": merge failed`)
	assert.Contains(t, r.body, "no such key: label")
}

func TestEnsemble_ExprIsValidatedAtStartup(t *testing.T) {
	branches := []model.Node{
		{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
		{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
	}
	for want, spec := range map[string]map[string]any{
		"must have expr": {"merge_mode": "expr"},
		"invalid expr":   {"merge_mode": "expr", "expr": `results.`},
		"undeclared":     {"merge_mode": "expr", "expr": `body.x`},
		"unknown field":  {"merge_mode": "concat", "expression": `results`},
	} {
		node := model.Node{Type: model.Ensemble, Nodes: branches, Config: model.NodeConfig{Spec: spec}}
		err := validateNode(&node)
		require.Error(t, err, want)
		assert.Contains(t, err.Error(), want)
	}
	node := model.Node{Type: model.Ensemble, Nodes: branches, Config: model.NodeConfig{Spec: map[string]any{"merge_mode": "expr", "expr": `results`}}}
	assert.NoError(t, validateNode(&node))
}

// A transform node reshapes the event between two services, and the HTTP
// node maps its request and its response with expressions.
func TestTransformAndNodeExpressionsInASequence(t *testing.T) {
	detector := jsonService(`{"detections": [{"label": "dog", "score": 0.9, "bbox": [1, 2, 3, 4]}, {"label": "cat", "score": 0.3, "bbox": [5, 6, 7, 8]}]}`)
	defer detector.Close()
	var cropCalls atomic.Int32
	cropper := echoService(&cropCalls)
	defer cropper.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		httpNode("  - ", "detect", detector.URL, "") +
		transformNode("  - ", "confident",
			"expr: |\n  with(body, \"detections\", body.detections.filter(d, d.score > 0.5))\nheaders:\n  X-Detections: 'size(body.detections)'\n") +
		httpNode("  - ", "crop", cropper.URL,
			"input_expr: '{\"boxes\": body.detections.map(d, d.bbox), \"k\": int(origin.fields.top_k)}'\n"+
				"output_expr: '{\"crops\": size(body.boxes), \"k\": body.k, \"content_type\": content_type}'\n")
	port := startYAML(t, syncGraph(flowYAML))

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/?top_k=3", port), strings.NewReader(`{}`))
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.JSONEq(t, `{"crops": 1, "k": 3, "content_type": "application/json"}`, string(body))
	assert.EqualValues(t, 1, cropCalls.Load())
}

// A failed expression is reported to the caller as 422, and the nodes after
// it are not called.
func TestExpressionFailureSkipsTheRestOfTheSequence(t *testing.T) {
	var calls atomic.Int32
	after := echoService(&calls)
	defer after.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "pick", "expr: 'body.detections[0].label'\n") +
		httpNode("  - ", "after", after.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{"detections": []}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `node \"pick\": expr`)
	assert.Zero(t, calls.Load())

	r = postTo(t, port, `{"detections": [{"label": "dog"}]}`, jsonHeader)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "dog", r.body)
}

// The cost limit of the graph stops an expression that does too much work.
func TestExpressions_CostLimitFromTheGraph(t *testing.T) {
	t.Cleanup(func() { expr.SetCostLimit(0) })
	graph := "expressions:\n  cost_limit: 500\n" + syncGraph("  type: sequence\n  nodes:\n"+
		transformNode("  - ", "count", "expr: 'lists.range(int(body.n)).map(i, i * 2).size()'\n"))
	port := startYAML(t, graph)

	r := postTo(t, port, `{"n": 10}`, jsonHeader)
	assert.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, "10", r.body)

	r = postTo(t, port, `{"n": 100000}`, jsonHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, "the cost limit of 500 was exceeded")
}

// A queue that drops events leaves its caller waiting in a WebSocket graph
// that replies, whose flow carries the messages of a whole connection:
// refused at start-up there. In HTTP request/reply mode every request has a
// flow of its own and the queue never drops: accepted, as it always was. An
// output, or overflow block, is accepted everywhere.
func TestQueue_DroppingQueueRefusedWhenTheGraphReplies(t *testing.T) {
	reader, err := model.NewReader()
	require.NoError(t, err)
	node := func(name, overflow string) string {
		out := transformNode("  - ", name, "expr: 'body'\n")
		return strings.Replace(out, "    name: "+name+"\n",
			"    name: "+name+"\n    queue:\n      size: 2\n      overflow: "+overflow+"\n", 1)
	}
	build := func(yaml string) error {
		graph, err := reader.ReadYAML(strings.NewReader(yaml))
		require.NoError(t, err)
		_, err = NewApp(*graph)
		return err
	}
	websocket := func(flowYAML string) string {
		return "input:\n  kind: websocket\n  spec:\n    port: 0\nflow:\n" + flowYAML
	}
	sequence := func(nodes string) string { return "  type: sequence\n  nodes:\n" + nodes }

	err = build(websocket(sequence(node("slow", "drop_oldest"))))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node "slow" has a queue that drops events (overflow "drop_oldest"), so it cannot be used in a WebSocket graph that replies`)
	require.NoError(t, build(websocket(sequence(node("slow", "block")))))
	require.NoError(t, build(websocket(sequence(node("slow", "drop_oldest")))+"output:\n  kind: stdout\n  spec: {}\n"))
	require.NoError(t, build(syncGraph(sequence(node("slow", "drop_oldest")))), "HTTP request/reply: one flow per request")

	// A node without a name is named by its label, as at run time.
	unnamed := strings.Replace(node("x", "drop_newest"), "    name: x\n", "", 1)
	err = build(websocket(sequence(unnamed)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node "transform-2" has a queue that drops events`)
}

// Start-up errors name a node without a name by its label (its kind and
// position in the flow), as errors at run time do: not as "".
func TestStartupErrorsNameUnnamedNodesByTheirLabel(t *testing.T) {
	reader, err := model.NewReader()
	require.NoError(t, err)
	build := func(flowYAML string) error {
		graph, err := reader.ReadYAML(strings.NewReader(syncGraph(flowYAML)))
		require.NoError(t, err)
		_, err = NewApp(*graph)
		return err
	}
	err = build("  type: sequence\n  queue:\n    size: 0\n  nodes:\n" + transformNode("  - ", "t", "expr: 'body'\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node "sequence-1": queue size must be at least 1`)

	unnamed := strings.Replace(transformNode("  - ", "t", "expr: 'body.'\n"), "    name: t\n", "", 1)
	err = build("  type: sequence\n  nodes:\n" + transformNode("  - ", "first", "expr: 'body'\n") + unnamed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node "transform-3"`)
	assert.NotContains(t, err.Error(), `node ""`)
}

// Parts added inside the branches of an ensemble do not survive the merge;
// those the event had when it entered the ensemble do (README, "Named
// parts").
func TestEnsemble_PartsOfBranchesAreDroppedAtTheMerge(t *testing.T) {
	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep", "parts:\n  kept: 'body.a'\n") +
		"  - type: ensemble\n    name: both\n    config:\n      spec:\n        merge_mode: concat\n    nodes:\n" +
		transformNode("    - ", "left", "parts:\n  left: 'body.a'\n") +
		transformNode("    - ", "right", "parts:\n  right: 'body.a'\n") +
		transformNode("  - ", "report", `expr: '{"kept": has(parts.kept), "left": has(parts.left), "right": has(parts.right)}'`+"\n")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{"a": 1}`, jsonHeader)
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"kept": true, "left": false, "right": false}`, r.body)
}

func TestExpressions_CostLimitMustNotBeNegative(t *testing.T) {
	t.Cleanup(func() { expr.SetCostLimit(0) })
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader("expressions:\n  cost_limit: -1\n" +
		syncGraph("  type: sequence\n  nodes:\n"+transformNode("  - ", "t", "expr: 'body'\n"))))
	require.NoError(t, err)
	_, err = NewApp(*graph)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cost_limit must not be negative")
}

// The pixel limit of the graph refuses, with 422, an image too large to
// decode; smaller images are processed.
func TestMedia_MaxImagePixelsFromTheGraph(t *testing.T) {
	t.Cleanup(func() { payload.SetMaxImagePixels(0) })
	graph := "media:\n  max_image_pixels: 100\n" + syncGraph("  type: sequence\n  nodes:\n"+
		transformNode("  - ", "count", "expr: 'pixels(body).elements'\n"))
	port := startYAML(t, graph)
	pngOf := func(width, height int) string {
		var buf bytes.Buffer
		require.NoError(t, png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))))
		return buf.String()
	}
	pngHeader := map[string]string{"Content-Type": "image/png"}

	r := postTo(t, port, pngOf(10, 10), pngHeader)
	assert.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, "300", r.body)

	r = postTo(t, port, pngOf(20, 10), pngHeader)
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, "the image is too large")
}

func TestMedia_MaxImagePixelsMustNotBeNegative(t *testing.T) {
	t.Cleanup(func() { payload.SetMaxImagePixels(0) })
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader("media:\n  max_image_pixels: -1\n" +
		syncGraph("  type: sequence\n  nodes:\n"+transformNode("  - ", "t", "expr: 'body'\n"))))
	require.NoError(t, err)
	_, err = NewApp(*graph)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "max_image_pixels must not be negative")
}
