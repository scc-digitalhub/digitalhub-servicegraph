// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

// Regression tests for Phase 2 of docs/design/hardening-tasks.md: event correlation
// in ensembles and the header-forwarding policy.

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func echoJSON(delay func() time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if delay != nil {
			time.Sleep(delay())
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
}

// The mixing experiment from the review: on a long-lived (asynchronous) flow,
// an ensemble with a multi-worker branch used to merge the outputs of
// different requests (23 of 60 in the original run). Joined by event ID there
// must be none.
func TestEnsemble_AsyncFlowDoesNotMixRequests(t *testing.T) {
	slow := echoJSON(func() time.Duration { return time.Duration(rand.Intn(30)) * time.Millisecond })
	defer slow.Close()
	fast := echoJSON(nil)
	defer fast.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\noutput:\n  kind: capture\n  spec:\n    id: mixing\nflow:\n" +
		"  type: ensemble\n  config:\n    spec:\n      merge_mode: concat\n  nodes:\n" +
		httpNode("  - ", "slow", slow.URL, "num_instances: 4\n") + httpNode("  - ", "fast", fast.URL, "")
	port := startYAML(t, y)

	const n = 60
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			postTo(t, port, fmt.Sprint(i), nil)
		}(i)
	}
	wg.Wait()
	require.Eventually(t, func() bool { return len(captured("mixing")) == n }, 10*time.Second, 20*time.Millisecond,
		"expected %d merged outputs", n)

	seen := map[int]bool{}
	for _, item := range captured("mixing") {
		var pair []int
		require.NoError(t, json.Unmarshal([]byte(item), &pair), item)
		require.Len(t, pair, 2, item)
		assert.Equal(t, pair[0], pair[1], "outputs of two different requests were merged: %s", item)
		seen[pair[0]] = true
	}
	assert.Len(t, seen, n, "every request must appear exactly once")
}

// With on_error: partial a failed branch is left out instead of failing the
// request.
func TestEnsemble_PartialPolicyFromYAML(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":1}`)
	}))
	defer good.Close()

	y := "input:\n  kind: http\n  spec:\n    port: 0\n    response_headers: [\"X-Ensemble-Failed-Branches\"]\nflow:\n" +
		"  type: ensemble\n  config:\n    spec:\n      merge_mode: concat\n      on_error: partial\n  nodes:\n" +
		httpNode("  - ", "primary", good.URL, "") + httpNode("  - ", "optional", bad.URL, "")
	r := postTo(t, startYAML(t, y), `{}`, nil)

	assert.Equal(t, http.StatusOK, r.status)
	assert.JSONEq(t, `[{"ok":1}]`, r.body)
	assert.Equal(t, "optional", r.header.Get("X-Ensemble-Failed-Branches"), "the reply names the branch that was left out")
}

// recorder is a service that records the headers of the requests it receives.
type recorder struct {
	*httptest.Server
	mu      sync.Mutex
	headers []http.Header
}

func newRecorder(respond func(w http.ResponseWriter)) *recorder {
	rec := &recorder{}
	rec.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.headers = append(rec.headers, r.Header.Clone())
		rec.mu.Unlock()
		respond(w)
	}))
	return rec
}

func (rec *recorder) last(t *testing.T) http.Header {
	t.Helper()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.NotEmpty(t, rec.headers, "service was not called")
	return rec.headers[len(rec.headers)-1]
}

var callerHeaders = map[string]string{
	"Authorization": "Bearer CLIENT-TOKEN",
	"Cookie":        "sid=abc",
	"X-Api-Key":     "client-key",
	"X-Tenant":      "acme",
	"Content-Type":  "application/json",
}

// By default (no forward_headers) all the caller's headers reach every
// service, while the response headers of one service are not sent to the next.
func TestHeaderForwarding_DefaultPolicy(t *testing.T) {
	first := newRecorder(func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/csv")
		w.Header().Set("Set-Cookie", "upstream=secret")
		w.Header().Set("X-Internal-Route", "blue")
		fmt.Fprint(w, `a,b`)
	})
	defer first.Close()
	second := newRecorder(func(w http.ResponseWriter) { fmt.Fprint(w, `ok`) })
	defer second.Close()

	port := startYAML(t, syncGraph("  type: sequence\n  nodes:\n"+httpNode("  - ", "a", first.URL, "")+httpNode("  - ", "b", second.URL, "")))
	require.Equal(t, http.StatusOK, postTo(t, port, `{}`, callerHeaders).status)

	for name, h := range map[string]http.Header{"first": first.last(t), "second": second.last(t)} {
		assert.Equal(t, "Bearer CLIENT-TOKEN", h.Get("Authorization"), "%s service must receive all caller headers", name)
		assert.Equal(t, "sid=abc", h.Get("Cookie"), "%s service must receive all caller headers", name)
		assert.Equal(t, "client-key", h.Get("X-Api-Key"), "%s service must receive all caller headers", name)
		assert.Equal(t, "acme", h.Get("X-Tenant"), "%s service must receive all caller headers", name)
	}
	// Content-Type describes the body being sent: the caller's for the first
	// service, the first service's response for the second.
	assert.Equal(t, "application/json", first.last(t).Get("Content-Type"))
	assert.Equal(t, "text/csv", second.last(t).Get("Content-Type"))
	// Nothing else of the first response travels on.
	assert.Empty(t, second.last(t).Get("Set-Cookie"))
	assert.Empty(t, second.last(t).Get("X-Internal-Route"))
}

// forward_headers makes the policy explicit per node.
func TestHeaderForwarding_ExplicitPolicy(t *testing.T) {
	respond := func(w http.ResponseWriter) { fmt.Fprint(w, `ok`) }
	passAuth := newRecorder(respond)
	defer passAuth.Close()
	nothing := newRecorder(respond)
	defer nothing.Close()
	everything := newRecorder(respond)
	defer everything.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		httpNode("  - ", "pass-auth", passAuth.URL, "forward_headers: [\"authorization\"]\n") +
		httpNode("  - ", "nothing", nothing.URL, "forward_headers: []\nheaders:\n  Authorization: Bearer NODE-TOKEN\n") +
		httpNode("  - ", "everything", everything.URL, "forward_headers: [\"*\"]\n")
	port := startYAML(t, syncGraph(flowYAML))
	require.Equal(t, http.StatusOK, postTo(t, port, `{}`, callerHeaders).status)

	h := passAuth.last(t)
	assert.Equal(t, "Bearer CLIENT-TOKEN", h.Get("Authorization"), "a named header is forwarded")
	assert.Empty(t, h.Get("X-Tenant"), "an explicit list forwards only what it names")
	assert.Empty(t, h.Get("Cookie"), "an explicit list forwards only what it names")

	// An explicit empty list forwards none of the caller's headers.
	h = nothing.last(t)
	assert.Empty(t, h.Get("X-Tenant"))
	assert.Empty(t, h.Get("Cookie"))
	assert.Empty(t, h.Get("X-Api-Key"))
	assert.Equal(t, "Bearer NODE-TOKEN", h.Get("Authorization"), "configured headers are always sent")

	// The caller's headers are still available to the third node: they travel
	// with the event's origin, not with the previous responses.
	h = everything.last(t)
	assert.Equal(t, "Bearer CLIENT-TOKEN", h.Get("Authorization"))
	assert.Equal(t, "sid=abc", h.Get("Cookie"))
	assert.Equal(t, "acme", h.Get("X-Tenant"))
}

func TestEnsembleSpecIsStrict(t *testing.T) {
	node := model.Node{
		Type:   model.Ensemble,
		Config: model.NodeConfig{Spec: map[string]any{"merge_mode": "concat", "on_eror": "partial"}},
		Nodes: []model.Node{
			{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
			{Type: model.Service, Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}},
		},
	}
	err := validateNode(&node)
	require.Error(t, err, "a misspelled ensemble option must be rejected at startup")
	assert.Contains(t, err.Error(), "on_eror")
}

// The event ID is sent to every service called for an event and returned to
// the caller, so logs on all sides can be matched.
func TestEventIDIsSentToServicesAndCaller(t *testing.T) {
	respond := func(w http.ResponseWriter) { fmt.Fprint(w, `ok`) }
	first := newRecorder(respond)
	defer first.Close()
	second := newRecorder(respond)
	defer second.Close()
	port := startYAML(t, syncGraph("  type: sequence\n  nodes:\n"+httpNode("  - ", "a", first.URL, "")+httpNode("  - ", "b", second.URL, "")))

	one := postTo(t, port, `{}`, nil)
	id := one.header.Get("X-Event-Id")
	require.NotEmpty(t, id, "the reply must carry the event ID")
	assert.Equal(t, id, first.last(t).Get("X-Event-Id"))
	assert.Equal(t, id, second.last(t).Get("X-Event-Id"))

	two := postTo(t, port, `{}`, nil)
	assert.NotEqual(t, id, two.header.Get("X-Event-Id"), "every request is a new event")
}

// A failed request reports the same ID, so the caller can quote it.
func TestEventIDIsReturnedWithErrors(t *testing.T) {
	bad := newRecorder(func(w http.ResponseWriter) { w.WriteHeader(http.StatusTeapot) })
	defer bad.Close()
	port := startYAML(t, syncGraph(httpNode("  ", "svc", bad.URL, "")))

	r := postTo(t, port, `{}`, nil)
	assert.Equal(t, http.StatusTeapot, r.status)
	assert.NotEmpty(t, r.header.Get("X-Event-Id"))
	assert.Equal(t, r.header.Get("X-Event-Id"), bad.last(t).Get("X-Event-Id"))
}
