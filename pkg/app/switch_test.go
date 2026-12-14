// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func namedService(name string, calls *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		fmt.Fprint(w, name)
	}))
}

// switchBranch renders a switch child: an HTTP node with an optional condition.
func switchBranch(name, url, condition string) string {
	node := httpNode("  - ", name, url, "")
	if condition == "" {
		return node
	}
	return strings.Replace(node, "    name: "+name+"\n", "    name: "+name+"\n    condition: '"+condition+"'\n", 1)
}

// A branch without a condition is the default branch, wherever it is listed.
func TestSwitch_DefaultBranchReceivesUnmatchedEvents(t *testing.T) {
	cats := namedService("cats", nil)
	defer cats.Close()
	fallback := namedService("fallback", nil)
	defer fallback.Close()
	dogs := namedService("dogs", nil)
	defer dogs.Close()

	flowYAML := "  type: switch\n  name: by-kind\n  nodes:\n" +
		switchBranch("cats", cats.URL, `$.kind == "cat"`) +
		switchBranch("fallback", fallback.URL, "") + // default, listed in the middle
		switchBranch("dogs", dogs.URL, `$.kind == "dog"`)
	port := startYAML(t, syncGraph(flowYAML))

	for body, want := range map[string]string{
		`{"kind": "cat"}`:  "cats",
		`{"kind": "dog"}`:  "dogs", // a later condition still wins over the default
		`{"kind": "bird"}`: "fallback",
		`not json`:         "fallback",
	} {
		r := postTo(t, port, body, nil)
		assert.Equal(t, http.StatusOK, r.status, body)
		assert.Equal(t, want, r.body, body)
	}
}

// An error from an earlier node goes around the switch: no branch is called
// for it, not even the default one.
func TestSwitch_ErrorEventsBypassBranches(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
	}))
	defer failing.Close()
	var branchCalls atomic.Int32
	a := namedService("a", &branchCalls)
	defer a.Close()
	fallback := namedService("fallback", &branchCalls)
	defer fallback.Close()

	flowYAML := "  type: sequence\n  nodes:\n" + httpNode("  - ", "first", failing.URL, "") +
		"  - type: switch\n    name: route\n    nodes:\n" +
		strings.ReplaceAll(switchBranch("a", a.URL, `$.x == 1`)+switchBranch("fallback", fallback.URL, ""), "\n  ", "\n    ")
	flowYAML = strings.Replace(flowYAML, "    nodes:\n  - ", "    nodes:\n    - ", 1)
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, `{"x": 1}`, nil)
	assert.Equal(t, http.StatusConflict, r.status)
	assert.Zero(t, branchCalls.Load(), "no switch branch may process an error event")
}

func TestSwitch_AtMostOneDefaultBranch(t *testing.T) {
	service := func(condition string) model.Node {
		return model.Node{Type: model.Service, Condition: condition,
			Config: model.NodeConfig{Kind: "http", Spec: map[string]any{"url": "http://example.com"}}}
	}
	node := model.Node{Type: model.Switch, Nodes: []model.Node{service(`$.a == 1`), service(""), service("")}}
	err := validateNode(&node)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most one branch without a condition")

	node = model.Node{Type: model.Switch, Nodes: []model.Node{service(`$.a == 1`), service("")}}
	assert.NoError(t, validateNode(&node))
}

// forward_params passes the caller's query parameters on; nothing is passed
// when it is not specified.
func TestHTTPNode_ForwardParams(t *testing.T) {
	var queries [3]atomic.Value
	service := func(i int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			queries[i].Store(r.URL.RawQuery)
			fmt.Fprint(w, `ok`)
		}))
	}
	unspecified, listed, all := service(0), service(1), service(2)
	defer unspecified.Close()
	defer listed.Close()
	defer all.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		httpNode("  - ", "unspecified", unspecified.URL, "") +
		httpNode("  - ", "listed", listed.URL+"/?fixed=1", "forward_params: [\"top_k\"]\nparams:\n  mode: fast\n") +
		httpNode("  - ", "all", all.URL, "forward_params: [\"*\"]\nparams:\n  top_k: \"9\"\n")
	port := startYAML(t, syncGraph(flowYAML))

	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/?top_k=3&lang=it", port), strings.NewReader(`{}`))
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	assert.Equal(t, "", queries[0].Load(), "nothing is forwarded when forward_params is not specified")
	assert.Equal(t, "fixed=1&mode=fast&top_k=3", queries[1].Load(), "only the listed parameter, next to the URL's own and the configured ones")
	assert.Equal(t, "lang=it&top_k=9", queries[2].Load(), "all parameters; a configured one wins over the caller's")
}
