// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/httpclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/wsclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/base"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/http"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/websocket"
)

// TestMain disables the global health server so that the multiple App
// instances spun up in integration tests do not all try to bind the same port.
func TestMain(m *testing.M) {
	os.Setenv("HEALTH_PORT", "0")
	os.Exit(m.Run())
}

// waitForPort polls until the App's source is listening on a non-zero port,
// or returns 0 if the timeout elapses.
func waitForPort(a *App, timeout time.Duration) int {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if p := a.SourcePort(); p > 0 {
			return p
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0
}

type mockSource struct {
	out chan any
}

func (m *mockSource) Out() <-chan any {
	return m.out
}

func (m *mockSource) Via(flow streams.Flow) streams.Flow {
	return flow
}

type mockSourceWithStart struct {
	mockSource
}

func (m *mockSourceWithStart) Start(factory sources.FlowFactory) {
	// do nothing
}

func (m *mockSourceWithStart) StartAsync(factory sources.FlowFactory, sink streams.Sink) {
	// do nothing
}

func TestNewApp_ValidGraph(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{
			Kind: "http",
			Spec: map[string]interface{}{
				"port": 8080,
			},
		},
		Flow: &model.Node{
			Type: model.Service,
			Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			},
		},
	}
	app, err := NewApp(graph)
	assert.NoError(t, err)
	assert.NotNil(t, app)
	assert.Equal(t, &graph, app.graph)
}

func TestNewApp_InvalidGraph(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "invalid"},
		Flow: &model.Node{
			Type: model.Service,
			Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			},
		},
	}
	app, err := NewApp(graph)
	assert.Error(t, err)
	assert.Nil(t, app)
}

func TestValidateGraph_InvalidInputKind(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "invalid"},
		Flow: &model.Node{
			Type: model.Service,
			Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			},
		},
	}
	err := validateGraph(&graph)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid")
}

func TestValidateGraph_InvalidOutputKind(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{
			Kind: "http",
			Spec: map[string]interface{}{
				"port": 8080,
			},
		},
		Output: &model.OutputSpec{Kind: "invalid"},
		Flow: &model.Node{
			Type: model.Service,
			Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			},
		},
	}
	err := validateGraph(&graph)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid")
}

func TestValidateNode_InvalidNodeType(t *testing.T) {
	node := &model.Node{
		Type: model.NodeType("invalid"),
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid node type")
}

func TestValidateNode_SequenceEmpty(t *testing.T) {
	node := &model.Node{
		Type:  model.Sequence,
		Nodes: []model.Node{},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "must have child nodes")
}

func TestValidateNode_EnsembleTooFewNodes(t *testing.T) {
	node := &model.Node{
		Type:   model.Ensemble,
		Config: model.NodeConfig{Spec: map[string]interface{}{"merge_mode": "concat"}},
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}},
		},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "at least two child nodes")
}

func TestValidateNode_EnsembleInvalidMergeMode(t *testing.T) {
	node := &model.Node{
		Type:   model.Ensemble,
		Config: model.NodeConfig{Spec: map[string]interface{}{"merge_mode": "invalid"}},
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}},
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}},
		},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "valid merge mode")
}

func TestValidateNode_SwitchTooFewNodes(t *testing.T) {
	node := &model.Node{
		Type: model.Switch,
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}},
		},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "at least two child nodes")
}

func TestValidateNode_SwitchInvalidCondition(t *testing.T) {
	node := &model.Node{
		Type: model.Switch,
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}, Condition: "invalid[jsonpath"},
			{Type: model.Service, Config: model.NodeConfig{
				Kind: "http",
				Spec: map[string]interface{}{
					"url": "http://example.com",
				},
			}},
		},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid JSONPath condition")
}

func TestValidateNode_ServiceInvalidConfig(t *testing.T) {
	node := &model.Node{
		Type:   model.Service,
		Config: model.NodeConfig{Kind: "invalid"},
	}
	err := validateNode(node)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid")
}

func TestValidateNode_SequenceValid(t *testing.T) {
	node := &model.Node{
		Type: model.Sequence,
		Nodes: []model.Node{
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
			},
		},
	}
	err := validateNode(node)
	assert.NoError(t, err)
}

func TestValidateNode_EnsembleValid(t *testing.T) {
	node := &model.Node{
		Type:   model.Ensemble,
		Config: model.NodeConfig{Spec: map[string]interface{}{"merge_mode": "concat"}},
		Nodes: []model.Node{
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
			},
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
			},
		},
	}
	err := validateNode(node)
	assert.NoError(t, err)
}

func TestValidateNode_SwitchValid(t *testing.T) {
	node := &model.Node{
		Type: model.Switch,
		Nodes: []model.Node{
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
				Condition: "$.value",
			},
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
			},
		},
	}
	err := validateNode(node)
	assert.NoError(t, err)
}

func TestValidateNode_ServiceValid(t *testing.T) {
	node := &model.Node{
		Type: model.Service,
		Config: model.NodeConfig{
			Kind: "http",
			Spec: map[string]interface{}{
				"url": "http://example.com",
			},
		},
		Nodes: []model.Node{
			{
				Type: model.Service,
				Config: model.NodeConfig{
					Kind: "http",
					Spec: map[string]interface{}{
						"url": "http://example.com",
					},
				},
			},
		},
	}
	err := validateNode(node)
	assert.NoError(t, err)
}

func TestIntegration_SimpleHTTPSync(t *testing.T) {
	// Create mock server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			w.Write(body)
		} else {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockServer.Close()

	// Read YAML
	file, err := os.Open("../../test/simple-http-sync.yaml")
	assert.NoError(t, err)
	defer file.Close()

	reader, err := model.NewReader()
	assert.NoError(t, err)

	graph, err := reader.ReadYAML(file)
	assert.NoError(t, err)

	// Use OS-assigned port to avoid clashes when tests run in parallel.
	graph.Input.Spec["port"] = 0
	graph.Input.Spec["host"] = "127.0.0.1" // loopback only: see startYAML
	graph.Flow.Nodes[0].Config.Spec["url"] = mockServer.URL

	app, err := NewApp(*graph)
	assert.NoError(t, err)

	// Run app in goroutine
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()

	port := waitForPort(app, 5*time.Second)
	assert.NotZero(t, port, "server failed to bind")

	// Send HTTP request
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d", port), "text/plain", bytes.NewReader([]byte("test message")))
	assert.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Contains(t, string(body), "test message")

	// Wait for context timeout or error
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-ctx.Done():
		// Timeout, app is still running, but test passed
	}
}

func TestIntegration_SimpleHTTPAsync(t *testing.T) {
	// Create mock server
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			w.Write(body)
		} else {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockServer.Close()

	// Read YAML
	file, err := os.Open("../../test/simple-http-async.yaml")
	assert.NoError(t, err)
	defer file.Close()

	reader, err := model.NewReader()
	assert.NoError(t, err)

	graph, err := reader.ReadYAML(file)
	assert.NoError(t, err)

	// Use OS-assigned port to avoid clashes when tests run in parallel.
	graph.Input.Spec["port"] = 0
	graph.Input.Spec["host"] = "127.0.0.1" // loopback only: see startYAML
	graph.Flow.Nodes[0].Config.Spec["url"] = mockServer.URL

	app, err := NewApp(*graph)
	assert.NoError(t, err)

	// Run app in goroutine
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()

	port := waitForPort(app, 5*time.Second)
	assert.NotZero(t, port, "server failed to bind")

	// Send HTTP request (async - no response expected, just verify no error)
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d", port), "text/plain", bytes.NewReader([]byte("test message")))
	assert.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)

	// Wait for context timeout or error
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-ctx.Done():
		// Timeout, app is still running, but test passed
	}
}

func TestIntegration_SimpleHTTPSyncEnsemble(t *testing.T) {
	// Create mock server that tracks requests
	var requestCount atomic.Int32 // both branches call the mock concurrently
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			requestCount.Add(1)
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			w.Write(body)
		} else {
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer mockServer.Close()

	// Read YAML
	file, err := os.Open("../../test/simple-http-sync-ensemble.yaml")
	assert.NoError(t, err)
	defer file.Close()

	reader, err := model.NewReader()
	assert.NoError(t, err)

	graph, err := reader.ReadYAML(file)
	assert.NoError(t, err)

	// Use OS-assigned port.
	graph.Input.Spec["port"] = 0
	graph.Input.Spec["host"] = "127.0.0.1" // loopback only: see startYAML
	graph.Flow.Nodes[0].Nodes[0].Config.Spec["url"] = mockServer.URL
	graph.Flow.Nodes[0].Nodes[1].Config.Spec["url"] = mockServer.URL

	app, err := NewApp(*graph)
	assert.NoError(t, err)

	// Run app in goroutine
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- app.Run()
	}()

	port := waitForPort(app, 5*time.Second)
	assert.NotZero(t, port, "server failed to bind")

	// Send HTTP request
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d", port), "text/plain", bytes.NewReader([]byte("test message")))
	assert.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)

	body, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	assert.Contains(t, string(body), "test message")

	// Verify both services were called (ensemble with concat mode)
	assert.Equal(t, int32(2), requestCount.Load())

	// Wait for context timeout or error
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-ctx.Done():
		// Timeout, app is still running, but test passed
	}
}

func TestIntegration_SimpleHTTPSyncSwitch(t *testing.T) {
	// Create mock servers for each service
	var mu sync.Mutex
	var calledServices []string
	record := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			calledServices = append(calledServices, name)
			mu.Unlock()
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusOK)
			w.Write(body)
		}
	}
	called := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := calledServices
		calledServices = nil
		return out
	}
	mockServer1 := httptest.NewServer(record("service-1"))
	defer mockServer1.Close()
	mockServer2 := httptest.NewServer(record("service-2"))
	defer mockServer2.Close()

	// Read YAML: two branches, conditions $.value == "test1" and $.value == "test2"
	file, err := os.Open("../../test/simple-http-sync-switch.yaml")
	assert.NoError(t, err)
	defer file.Close()

	reader, err := model.NewReader()
	assert.NoError(t, err)

	graph, err := reader.ReadYAML(file)
	assert.NoError(t, err)

	// Use OS-assigned port.
	graph.Input.Spec["port"] = 0
	graph.Input.Spec["host"] = "127.0.0.1" // loopback only: see startYAML
	graph.Flow.Nodes[0].Nodes[0].Config.Spec["url"] = mockServer1.URL
	graph.Flow.Nodes[0].Nodes[1].Config.Spec["url"] = mockServer2.URL

	app, err := NewApp(*graph)
	assert.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = app.RunWithContext(ctx) }()

	port := waitForPort(app, 5*time.Second)
	assert.NotZero(t, port, "server failed to bind")
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)

	post := func(body string) (int, string) {
		resp, err := http.Post(baseURL, "application/json", bytes.NewReader([]byte(body)))
		assert.NoError(t, err)
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// Each event goes to the branch whose condition it matches.
	status, _ := post(`{"value": "test1"}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"service-1"}, called())

	status, _ = post(`{"value": "test2"}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, []string{"service-2"}, called())

	// No condition matches and there is no default branch: the event is an
	// error (it used to be sent to the last branch regardless of its condition).
	status, body := post(`{"value": "something else"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, status)
	assert.Contains(t, body, "matches no branch condition")
	assert.Empty(t, called())
}

func TestValidateGraph_OutputsList_NoEnabledEntry(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 8080}},
		Flow: &model.Node{
			Type:   model.Service,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]interface{}{"url": "http://example.com"}},
		},
		Outputs: []model.OutputEntry{
			{OutputSpec: model.OutputSpec{Kind: "stdout"}, Enabled: false},
			{OutputSpec: model.OutputSpec{Kind: "ignore"}, Enabled: false},
		},
	}
	err := validateGraph(&graph)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "enabled")
}

func TestValidateGraph_OutputsList_ValidWithOneEnabled(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 8080}},
		Flow: &model.Node{
			Type:   model.Service,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]interface{}{"url": "http://example.com"}},
		},
		Outputs: []model.OutputEntry{
			{OutputSpec: model.OutputSpec{Kind: "stdout"}, Enabled: true},
			{OutputSpec: model.OutputSpec{Kind: "ignore"}, Enabled: false},
		},
	}
	err := validateGraph(&graph)
	assert.NoError(t, err)
}

func TestValidateGraph_OutputsList_UnknownKind(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 8080}},
		Flow: &model.Node{
			Type:   model.Service,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]interface{}{"url": "http://example.com"}},
		},
		Outputs: []model.OutputEntry{
			{OutputSpec: model.OutputSpec{Kind: "unknownsink"}, Enabled: true},
		},
	}
	err := validateGraph(&graph)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknownsink")
}

func TestMultiSink_SingleSink(t *testing.T) {
	// With exactly one sink, newMultiSink should return the sink itself.
	s := newSimpleSink()
	result := newMultiSink([]streams.Sink{s})
	assert.Equal(t, s, result)
	close(s.In())
	s.AwaitCompletion()
}

func TestMultiSink_MultipleSinks(t *testing.T) {
	// Two sinks: every message should arrive at both.
	s1 := newSimpleSink()
	s2 := newSimpleSink()

	ms := newMultiSink([]streams.Sink{s1, s2})

	ms.In() <- []byte("hello")
	ms.In() <- []byte("world")
	close(ms.In())
	ms.AwaitCompletion()

	assert.Equal(t, []any{[]byte("hello"), []byte("world")}, s1.received())
	assert.Equal(t, []any{[]byte("hello"), []byte("world")}, s2.received())
}

func TestValidateGraph_OutputsList_DuplicateKind(t *testing.T) {
	graph := model.Graph{
		Input: &model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 8080}},
		Flow: &model.Node{
			Type:   model.Service,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]interface{}{"url": "http://example.com"}},
		},
		Outputs: []model.OutputEntry{
			{OutputSpec: model.OutputSpec{Kind: "stdout"}, Enabled: true},
			{OutputSpec: model.OutputSpec{Kind: "stdout"}, Enabled: false},
		},
	}
	err := validateGraph(&graph)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate")
}

// simpleSink collects messages for assertion in tests.
type simpleSink struct {
	in   chan any
	done chan struct{}
	msgs []any
	mu   sync.Mutex
}

func newSimpleSink() *simpleSink {
	s := &simpleSink{
		in:   make(chan any, 16),
		done: make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		for msg := range s.in {
			s.mu.Lock()
			s.msgs = append(s.msgs, msg)
			s.mu.Unlock()
		}
	}()
	return s
}

func (s *simpleSink) In() chan<- any   { return s.in }
func (s *simpleSink) AwaitCompletion() { <-s.done }
func (s *simpleSink) received() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]any, len(s.msgs))
	copy(cp, s.msgs)
	return cp
}
