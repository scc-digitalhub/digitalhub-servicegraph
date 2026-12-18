// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources"
)

// Every kind documented in the README must be registered in the binary (the
// webhook and websocket sinks used to be documented but not linked in).
func TestDocumentedKindsAreRegistered(t *testing.T) {
	for _, kind := range []string{"http", "websocket", "mjpeg", "rtsp"} {
		if _, err := sources.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("source kind %q is not registered: %v", kind, err)
		}
	}
	for _, kind := range []string{"stdout", "file", "folder", "ignore", "errorlog", "webhook", "websocket", "mjpeg"} {
		if _, err := sinks.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("sink kind %q is not registered: %v", kind, err)
		}
	}
	for _, kind := range []string{"http", "websocket", "openinference", "transform", "media", "openai"} {
		if _, err := nodes.RegistrySingleton.GetConverter(kind); err != nil {
			t.Errorf("node kind %q is not registered: %v", kind, err)
		}
	}
}

// Every pipeline shipped with the repository is a valid graph: the examples
// and the test configurations.
func TestValidate_ShippedPipelines(t *testing.T) {
	var files []string
	for _, pattern := range []string{"examples/*/*.yaml", "test/*.yaml"} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, matches...)
	}
	checked := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// Graphs have a top-level "flow" key; the other YAML files of the
		// examples (Compose files, stream server settings) do not.
		if !strings.HasPrefix(string(data), "flow:") && !strings.Contains(string(data), "\nflow:") {
			continue
		}
		var out strings.Builder
		if err := validateConfig(file, nil, &out); err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if !strings.HasPrefix(out.String(), file+": valid\n") {
			t.Errorf("%s: unexpected output %q", file, out.String())
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("expected to find the pipelines of the examples, checked only %d files", checked)
	}
}

func writeGraph(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "graph.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Validation describes a valid graph and starts nothing: the port of the
// source may be in use, and the file of a sink is not created.
func TestValidate_StartsNothing(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	sinkFile := filepath.Join(t.TempDir(), "results.txt")
	path := writeGraph(t, fmt.Sprintf(`
input:
  kind: "http"
  spec: {port: %d, host: "127.0.0.1"}
output:
  kind: "file"
  spec: {file_name: %q}
flow:
  type: "sequence"
  nodes:
    - type: "switch"
      nodes:
        - type: "service"
          name: "cats"
          when: 'body.kind == "cat"'
          config: {kind: "http", spec: {url: "http://service.invalid:1/cats"}}
        - type: "foreach"
          name: "each"
          config: {spec: {items: 'body.items'}}
          nodes:
            - type: "service"
              name: "shrink"
              config: {kind: "media", spec: {ops: [{resize: {width: 10}}]}}
`, port, sinkFile))

	var out strings.Builder
	if err := validateConfig(path, nil, &out); err != nil {
		t.Fatal(err)
	}
	want := path + ": valid\n  source: http, results to file\n  flow:   sequence(switch(http, foreach(media)))\n"
	// The description comes first; the warnings of the graph follow it.
	if !strings.HasPrefix(out.String(), want) || strings.Contains(strings.TrimPrefix(out.String(), want), "\n  source") {
		t.Fatalf("got:\n%s\nwant, before any warning:\n%s", out.String(), want)
	}
	if _, err := os.Stat(sinkFile); !os.IsNotExist(err) {
		t.Fatalf("validation must not create the file of the sink (stat: %v)", err)
	}

	// Parameter overrides are applied before the graph is checked.
	out.Reset()
	if err := validateConfig(path, map[string]string{"shrink.ops": "none"}, &out); err == nil {
		t.Fatal("an override that breaks the graph must be reported")
	}
	if err := validateConfig(path, map[string]string{"cats.url": "http://other.invalid/"}, &out); err != nil {
		t.Fatal(err)
	}
}

// What is wrong with a graph is reported as it would be at start-up.
func TestValidate_InvalidGraphs(t *testing.T) {
	graph := func(node string) string {
		return "input:\n  kind: \"http\"\n  spec: {port: 8080}\nflow:\n  type: \"sequence\"\n  nodes:\n" + node
	}
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"an expression that does not compile",
			graph("    - type: service\n      config: {kind: transform, spec: {expr: 'body.'}}\n"), "invalid expr"},
		{"an unknown node kind",
			graph("    - type: service\n      config: {kind: teleport, spec: {}}\n"), "teleport"},
		{"an unknown setting",
			graph("    - type: service\n      config: {kind: http, spec: {url: 'http://x', retries: 3}}\n"), "retries"},
		{"an unknown operation",
			graph("    - type: service\n      config: {kind: media, spec: {ops: [sharpen]}}\n"), `unknown operation "sharpen"`},
		{"the node is named in the error",
			graph("    - type: service\n      name: relabel\n      config: {kind: transform, spec: {expr: 'body.'}}\n"), `node "relabel": transform node has invalid expr`},
		{"a node that drops events in a graph that replies",
			graph("    - type: service\n      name: speech\n      config: {kind: media, spec: {ops: [vad]}}\n"), "may drop events"},
		{"no flow", "input:\n  kind: \"http\"\n  spec: {port: 8080}\n", "missing required 'flow'"},
		{"not YAML", "flow: [unterminated\n", "failed to parse config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out strings.Builder
			err := validateConfig(writeGraph(t, tt.content), nil, &out)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("expected an error with %q, got %v", tt.want, err)
			}
			if out.Len() != 0 {
				t.Fatalf("nothing must be written for an invalid graph, got %q", out.String())
			}
		})
	}
	if err := validateConfig(filepath.Join(t.TempDir(), "missing.yaml"), nil, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "failed to open config") {
		t.Fatalf("a missing file must be reported, got %v", err)
	}
}

// A graph with several things wrong says them all, as text and as JSON; a
// valid one is described with its warnings.
func TestValidate_EveryErrorAndTheWarnings(t *testing.T) {
	broken := writeGraph(t, `
input: {kind: http, spec: {port: 8080}}
flow:
  type: sequence
  nodes:
    - type: service
      name: relabel
      config: {kind: transform, spec: {expr: 'body.'}}
    - type: service
      name: jump
      config: {kind: teleport, spec: {}}
`)
	var out strings.Builder
	err := validateConfig(broken, nil, &out)
	if err == nil || strings.Count(err.Error(), "\n"+broken+": invalid: ") != 1 ||
		!strings.Contains(err.Error(), `node "relabel"`) || !strings.Contains(err.Error(), "teleport") {
		t.Fatalf("expected the two errors, one per line, got %v", err)
	}

	out.Reset()
	if err := validateJSON(broken, nil, &out); !errors.Is(err, errInvalid) {
		t.Fatalf("expected the graph to be reported as not valid, got %v", err)
	}
	var document validation
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("the output is not one JSON document: %v\n%s", err, out.String())
	}
	if document.Valid || len(document.Diagnostics) != 2 ||
		document.Diagnostics[0].Node != "relabel" || document.Diagnostics[0].Path != "flow.nodes[0]" || document.Diagnostics[0].Severity != "error" ||
		document.Diagnostics[1].Node != "jump" || document.Diagnostics[1].Path != "flow.nodes[1]" {
		t.Errorf("unexpected document:\n%s", out.String())
	}
	if strings.Contains(out.String(), `\u003c`) {
		t.Errorf("the document must keep < as it is:\n%s", out.String())
	}

	warned := writeGraph(t, `
input: {kind: http, spec: {port: 8080}}
flow:
  type: service
  config: {kind: http, spec: {url: "http://service/", headers: {Authorization: "Bearer abc"}}}
`)
	out.Reset()
	if err := validateConfig(warned, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{": valid\n", "  warning: node \"http-1\" does not set forward_headers", "  warning: flow.config.spec.headers.Authorization is a credential written in the file", "  warning: 1 node(s) have no name (http-1)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if err := validateJSON(warned, nil, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil || !document.Valid || len(document.Diagnostics) != 3 || document.Diagnostics[0].Severity != "warning" || document.Flow != "http" {
		t.Errorf("unexpected document (%v):\n%s", err, out.String())
	}
}
