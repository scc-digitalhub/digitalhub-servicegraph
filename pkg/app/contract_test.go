// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for the hardening work tracked in docs/design/hardening-tasks.md
// (Phase 0: defects; Phase 1: synchronous error contract).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureSink records the bodies of the events it receives. Each Convert of
// the "capture" kind with spec {id: X} is retrievable through captured(X).
type captureSink struct {
	in    chan any
	done  chan struct{}
	mu    sync.Mutex
	items []string
	at    []time.Time // arrival time of each item
}

func (c *captureSink) In() chan<- any   { return c.in }
func (c *captureSink) AwaitCompletion() { <-c.done }
func (c *captureSink) run() {
	defer close(c.done)
	for e := range c.in {
		c.mu.Lock()
		c.at = append(c.at, time.Now())
		if ev, ok := e.(streams.Event); ok {
			c.items = append(c.items, string(ev.GetBody()))
		} else {
			c.items = append(c.items, fmt.Sprint(e))
		}
		c.mu.Unlock()
	}
}
func (c *captureSink) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.items...)
}

var captures sync.Map // id -> *captureSink

type captureProcessor struct{}

func (captureProcessor) Convert(spec model.OutputSpec) (streams.Sink, error) {
	c := &captureSink{in: make(chan any), done: make(chan struct{})}
	go c.run()
	captures.Store(fmt.Sprint(spec.Spec["id"]), c)
	return c, nil
}
func (captureProcessor) Validate(model.OutputSpec) error { return nil }

func init() { sinks.RegistrySingleton.Register("capture", captureProcessor{}) }

func captured(id string) []string {
	if c, ok := captures.Load(id); ok {
		return c.(*captureSink).snapshot()
	}
	return nil
}

// startYAML parses the YAML graph, runs it and returns the source port.
func startYAML(t *testing.T, y string) int {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader(y))
	require.NoError(t, err)
	// Listen on loopback only. A source listening on all interfaces can have
	// its OS-assigned port bound again, on 127.0.0.1 specifically, by a test
	// server of another test binary running in parallel, which then receives
	// the requests meant for this source.
	if graph.Input.Kind == "http" {
		graph.Input.Spec["host"] = "127.0.0.1"
	}
	a, err := NewApp(*graph)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = a.RunWithContext(ctx) }()
	port := waitForPort(a, 5*time.Second)
	require.NotZero(t, port, "source failed to bind")
	return port
}

type reply struct {
	status  int
	header  http.Header
	body    string
	elapsed time.Duration
}

// postTo sends a request to the source. It reports failures with t.Errorf
// rather than stopping the test, so it is safe to call from goroutines the
// test starts (require would call t.FailNow, which must only be called from
// the test's own goroutine); a failed request returns a zero reply.
func postTo(t *testing.T, port int, body string, headers map[string]string) reply {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/", port), strings.NewReader(body))
	if err != nil {
		t.Errorf("building the request: %v", err)
		return reply{}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	start := time.Now()
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Errorf("request failed: %v", err)
		return reply{}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("response body must be readable (Content-Length must match): %v", err)
	}
	return reply{resp.StatusCode, resp.Header, string(b), time.Since(start)}
}

// syncGraph builds a synchronous HTTP graph (no output) around the given flow.
func syncGraph(flowYAML string) string {
	return "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 10\nflow:\n" + flowYAML
}

func httpNode(indent, name, url, extra string) string {
	pad := strings.Repeat(" ", len(indent))
	out := fmt.Sprintf("%stype: service\n%sname: %s\n%sconfig:\n%s  kind: http\n%s  spec:\n%s    url: %s\n", indent, pad, name, pad, pad, pad, pad, url)
	for _, line := range strings.Split(strings.TrimRight(extra, "\n"), "\n") {
		if line != "" {
			out += pad + "    " + line + "\n"
		}
	}
	return out
}

func unusedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

// Phase 1: a failing service is reported to the synchronous caller at once,
// with the upstream status and a JSON body, instead of a 504 after the
// processing timeout.
func TestSyncContract_UpstreamErrorStatusIsReturned(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		upstream   string
		wantBody   string
		upstreamCT string
	}{
		{"json error body is passed through", http.StatusNotFound, `{"detail":"no such model"}`, `{"detail":"no such model"}`, "application/json"},
		{"text error body is wrapped", http.StatusUnprocessableEntity, `bad tensor`, `{"error":"bad tensor"}`, "text/plain"},
		{"empty error body gets the status text", http.StatusServiceUnavailable, ``, `{"error":"Service Unavailable"}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.upstreamCT != "" {
					w.Header().Set("Content-Type", tc.upstreamCT)
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.upstream)
			}))
			defer up.Close()
			port := startYAML(t, syncGraph(httpNode("  ", "svc", up.URL, "")))

			r := postTo(t, port, `{}`, nil)
			assert.Equal(t, tc.status, r.status)
			assert.JSONEq(t, tc.wantBody, r.body)
			assert.Equal(t, "application/json", r.header.Get("Content-Type"))
			assert.Less(t, r.elapsed, 3*time.Second, "error must not wait for process_timeout")
		})
	}
}

func TestSyncContract_UnreachableServiceIs502(t *testing.T) {
	port := startYAML(t, syncGraph(httpNode("  ", "svc", "http://"+unusedAddr(t)+"/", "")))
	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusBadGateway, r.status)
	var body map[string]string
	require.NoError(t, json.Unmarshal([]byte(r.body), &body), "error body must be valid JSON: %s", r.body)
	assert.NotEmpty(t, body["error"])
}

// A failure in the first node skips the following nodes and still reaches the caller.
func TestSyncContract_ErrorSkipsLaterNodes(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer bad.Close()
	var secondCalls atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { secondCalls.Add(1) }))
	defer second.Close()
	port := startYAML(t, syncGraph("  type: sequence\n  nodes:\n"+httpNode("  - ", "a", bad.URL, "")+httpNode("  - ", "b", second.URL, "")))

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusForbidden, r.status)
	assert.Zero(t, secondCalls.Load())
}

// A failed ensemble branch fails the request instead of being concatenated
// into a 200 response.
func TestSyncContract_EnsembleBranchFailureIsAnError(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"detail":"slow down"}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":1}`)
	}))
	defer good.Close()
	port := startYAML(t, syncGraph("  type: ensemble\n  config:\n    spec:\n      merge_mode: concat\n  nodes:\n"+
		httpNode("  - ", "a", good.URL, "")+httpNode("  - ", "b", bad.URL, "")))

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusTooManyRequests, r.status)
	assert.JSONEq(t, `{"detail":"slow down"}`, r.body)
}

// Every node of a branch that is itself a sequence must run (the fan-out used
// to deliver events straight to the last node of each branch).
func TestEnsembleBranchSequenceRunsEveryNode(t *testing.T) {
	var firstCalls atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `"from-first"`)
	}))
	defer first.Close()
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	}))
	defer echo.Close()
	flowYAML := "  type: ensemble\n  config:\n    spec:\n      merge_mode: concat\n  nodes:\n" +
		"  - type: sequence\n    nodes:\n" + httpNode("    - ", "a1", first.URL, "") + httpNode("    - ", "a2", echo.URL, "") +
		httpNode("  - ", "b", echo.URL, "")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `"input"`, nil)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, int32(1), firstCalls.Load(), "first node of the branch sequence was bypassed")
	assert.JSONEq(t, `["from-first","input"]`, r.body)
}

// Ensemble branches share the incoming event; building their requests must
// not mutate it. Run with -race.
func TestEnsembleBranchesDoNotMutateSharedEvent(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `1`)
	}))
	defer echo.Close()
	flowYAML := "  type: sequence\n  nodes:\n" + httpNode("  - ", "first", echo.URL, "") +
		"  - type: ensemble\n    config:\n      spec:\n        merge_mode: concat\n    nodes:\n" +
		httpNode("    - ", "a", echo.URL, "headers:\n  X-Branch: a\n") + httpNode("    - ", "b", echo.URL, "headers:\n  X-Branch: b\n")
	port := startYAML(t, syncGraph(flowYAML))
	for i := 0; i < 20; i++ {
		assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	}
}

// The reply carries only allow-listed headers and a Content-Length matching
// the (possibly templated) body.
func TestSyncContract_ReplyHeadersAndContentLength(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "7")
		w.Header().Set("Set-Cookie", "session=secret")
		w.Header().Set("X-Model-Version", "v7")
		fmt.Fprint(w, `{"a":1}`)
	}))
	defer up.Close()
	y := "input:\n  kind: http\n  spec:\n    port: 0\n    response_headers: [\"x-model-version\"]\nflow:\n" +
		httpNode("  ", "svc", up.URL, `output_template: '{"wrapped": {{.}}, "note": "longer than the upstream body"}'`+"\n")
	port := startYAML(t, y)

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `{"wrapped": {"a":1}, "note": "longer than the upstream body"}`, r.body)
	assert.Equal(t, fmt.Sprint(len(r.body)), r.header.Get("Content-Length"))
	assert.Empty(t, r.header.Get("Set-Cookie"), "upstream cookies must not be forwarded")
	assert.Equal(t, "v7", r.header.Get("X-Model-Version"), "headers listed in response_headers are forwarded")
}

// A compressed upstream response is decoded before it reaches the next node,
// even when the caller sent Accept-Encoding.
func TestAcceptEncodingIsNotForwarded(t *testing.T) {
	var seen atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.Header.Get("Accept-Encoding"))
		fmt.Fprint(w, `ok`)
	}))
	defer up.Close()
	port := startYAML(t, syncGraph(httpNode("  ", "svc", up.URL, "")))
	postTo(t, port, `{}`, map[string]string{"Accept-Encoding": "br"})
	assert.NotEqual(t, "br", seen.Load(), "the caller's Accept-Encoding must not be forwarded upstream")
}

// max_retries / retry_backoff_ms / params used to be dropped when the node was built.
func TestHTTPNodeHonoursRetriesAndParams(t *testing.T) {
	var calls atomic.Int32
	var query atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.URL.RawQuery)
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `ok`)
	}))
	defer up.Close()
	port := startYAML(t, syncGraph(httpNode("  ", "svc", up.URL, "max_retries: 5\nretry_backoff_ms: 5\nparams:\n  model: resnet\n")))

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, int32(3), calls.Load())
	assert.Equal(t, "model=resnet", query.Load())
}

// The outputs list takes precedence over the legacy single output.
func TestOutputsTakePrecedenceOverOutput(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `result`) }))
	defer up.Close()
	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: capture\n  spec:\n    id: legacy\noutputs:\n" +
		"  - kind: capture\n    enabled: true\n    spec:\n      id: list\nflow:\n" + httpNode("  ", "svc", up.URL, "")
	before := metricEventsIn.Value()
	port := startYAML(t, y)

	assert.Equal(t, http.StatusOK, postTo(t, port, `{}`, nil).status)
	assert.Eventually(t, func() bool { return len(captured("list")) == 1 }, 3*time.Second, 20*time.Millisecond)
	assert.Empty(t, captured("legacy"))
	assert.Equal(t, before+1, metricEventsIn.Value(), "servicegraph_events_in_total must count accepted events")
}

// Stream-only sources need an output; this used to panic at start-up.
func TestStreamOnlySourceRequiresOutput(t *testing.T) {
	for kind, spec := range map[string]map[string]any{
		"mjpeg": {"url": "http://127.0.0.1:1/stream"},
		"rtsp":  {"url": "rtsp://127.0.0.1:1/stream", "media_type": "video"},
	} {
		graph := model.Graph{
			Input: &model.InputSpec{Kind: kind, Spec: spec},
			Flow:  &model.Node{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
		}
		_, err := NewApp(graph)
		require.Error(t, err, kind)
		assert.Contains(t, err.Error(), "requires an 'output'")

		graph.Output = &model.OutputSpec{Kind: "ignore"}
		_, err = NewApp(graph)
		assert.NoError(t, err, kind)
	}
}

func TestEnsembleTemplateIsValidatedAtStartup(t *testing.T) {
	node := model.Node{
		Type:   model.Ensemble,
		Config: model.NodeConfig{Spec: map[string]any{"merge_mode": "concat_template", "template": "{{ .broken "}},
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
			{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
		},
	}
	err := validateNode(&node)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid template")
}

// A pipeline slower than the old fixed 10 s write timeout, but within the
// process timeout, must still get its reply; one that exceeds the process
// timeout must get the 504 rather than a dropped connection.
func TestSyncContract_WriteTimeoutOutlastsProcessTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for real timeouts")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(3 * time.Second):
		case <-r.Context().Done():
		}
		fmt.Fprint(w, `done`)
	}))
	defer slow.Close()

	// process_timeout 2 s: the derived write timeout (7 s) leaves room to write the 504.
	y := "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 2\nflow:\n" + httpNode("  ", "svc", slow.URL, "")
	r := postTo(t, startYAML(t, y), `{}`, nil)
	assert.Equal(t, http.StatusGatewayTimeout, r.status)
	assert.JSONEq(t, `{"error":"Processing timeout"}`, r.body)

	// process_timeout 5 s: a 3 s pipeline is answered normally.
	y = "input:\n  kind: http\n  spec:\n    port: 0\n    process_timeout: 5\nflow:\n" + httpNode("  ", "svc", slow.URL, "")
	r = postTo(t, startYAML(t, y), `{}`, nil)
	assert.Equal(t, http.StatusOK, r.status)
	assert.Equal(t, "done", r.body)
}
