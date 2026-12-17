// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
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
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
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
