// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openaiclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/transform"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/webhook"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
)

func graphOf(t *testing.T, yaml string) model.Graph {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader(yaml))
	require.NoError(t, err)
	return *graph
}

const manyErrors = `
input:
  kind: mjpeg
  spec: {url: "http://camera/stream"}
flow:
  type: sequence
  nodes:
    - type: service
      name: relabel
      config: {kind: transform, spec: {expr: 'body.'}}
    - type: service
      config: {kind: teleport, spec: {}}
    - type: switch
      name: route
      nodes:
        - type: service
          name: only
          when: 'body.x >'
          config: {kind: transform, spec: {expr: 'body'}}
    - type: foreach
      name: each
      config: {spec: {items: 'body.items'}}
      nodes:
        - type: service
          name: relabel
          queue: {size: 0}
          config: {kind: transform, spec: {expr: 'body'}}
`

// Every error that does not depend on another is found, each with the node
// it is about and where in the graph it is, in the order start-up would
// meet them.
func TestDiagnose_FindsEveryError(t *testing.T) {
	found := Diagnose(graphOf(t, manyErrors))
	var lines []string
	for _, d := range found {
		assert.Equal(t, SeverityError, d.Severity)
		lines = append(lines, d.Path+" | "+d.Node+" | "+strings.SplitN(d.Message, "\n", 2)[0])
	}
	require.Len(t, found, 7, strings.Join(lines, "\n"))
	for i, want := range []string{
		`input |  | source kind "mjpeg" has no request/reply mode`,
		`flow.nodes[3].nodes[0] | relabel | duplicate node name "relabel" in graph`,
		`flow.nodes[0] | relabel | node "relabel": transform node has invalid expr`,
		`flow.nodes[1] | teleport-3 | node "teleport-3": registry for services failed to find: teleport`,
		`flow.nodes[2] | route | switch node must have at least two child nodes`,
		`flow.nodes[2] | route | switch node "route": branch "only" has an invalid when`,
		`flow.nodes[3].nodes[0] | relabel | node "relabel": queue size must be at least 1`,
	} {
		assert.True(t, strings.HasPrefix(lines[i], want), "diagnostic %d is %q, expected %q", i, lines[i], want)
	}
}

// Starting stops at the first of them: what NewApp fails with is unchanged.
func TestDiagnose_TheFirstErrorIsTheOneThatStopsTheGraph(t *testing.T) {
	found := Diagnose(graphOf(t, manyErrors))
	_, err := NewApp(graphOf(t, manyErrors))
	require.Error(t, err)
	assert.Equal(t, found[0].Message, err.Error())

	valid := `
input: {kind: http, spec: {port: 8080}}
flow:
  type: service
  name: relabel
  config: {kind: transform, spec: {expr: 'body'}}
`
	assert.Empty(t, Diagnose(graphOf(t, valid)))
	assert.Empty(t, Warnings(graphOf(t, valid), []byte(valid)))

	missing := Diagnose(model.Graph{})
	require.Len(t, missing, 2)
	assert.Contains(t, missing[0].Message, "'input'")
	assert.Contains(t, missing[1].Message, "'flow'")
}

// A node that may drop events is refused where every event must be answered,
// once the nodes themselves are valid.
func TestDiagnose_DroppingNodes(t *testing.T) {
	found := Diagnose(graphOf(t, `
input: {kind: http, spec: {port: 8080}}
flow:
  type: sequence
  nodes:
    - type: service
      name: speech
      config: {kind: media, spec: {ops: [vad]}}
    - type: service
      name: again
      config: {kind: media, spec: {ops: [vad]}}
`))
	require.Len(t, found, 2)
	assert.Equal(t, "speech", found[0].Node)
	assert.Equal(t, "flow.nodes[1]", found[1].Path)
	assert.Contains(t, found[1].Message, "may drop events")
}

const warned = `
input:
  kind: mjpeg
  spec: {url: "http://camera/stream"}
outputs:
  - kind: webhook
    enabled: true
    spec: {url: "http://sink/results", headers: {X-Api-Key: "k-1"}}
flow:
  type: sequence
  name: watch
  nodes:
    - type: service
      config:
        kind: http
        spec: {url: "http://detector/detect", headers: {Authorization: "Bearer abc", Accept: "application/json"}}
    - type: service
      name: ask
      config:
        kind: openai
        spec: {base_url: "http://llm/v1", model: m, api_key: "sk-123", messages: [{role: user, content: "hi"}]}
`

// What is valid and should not be left in a new graph is said, and does not
// stop the graph.
func TestWarnings(t *testing.T) {
	require.Empty(t, Diagnose(graphOf(t, warned)))
	found := Warnings(graphOf(t, warned), []byte(warned))
	var lines []string
	for _, d := range found {
		assert.Equal(t, SeverityWarning, d.Severity)
		lines = append(lines, d.Path+" | "+d.Message)
	}
	all := strings.Join(lines, "\n")
	require.Len(t, found, 7, all)
	for _, want := range []string{
		`flow.nodes[0].config.spec | node "http-2" does not set forward_headers`,
		`outputs[0].spec | the webhook sink does not set forward_headers`,
		`flow.nodes[0].config.spec.headers.Authorization | flow.nodes[0].config.spec.headers.Authorization is a credential written in the file`,
		`flow.nodes[1].config.spec.api_key | `,
		`outputs[0].spec.headers.X-Api-Key | `,
		`flow | 1 node(s) have no name (http-2)`,
		`flow.nodes[0] | the mjpeg source feeds node "http-2", which calls a service, and no queue is in front of it`,
	} {
		assert.Contains(t, all, want)
	}
	assert.NotContains(t, all, "Accept")
}

// The same graph written as it should be has none.
func TestWarnings_NoneForAGraphWrittenWithCare(t *testing.T) {
	careful := `
input:
  kind: mjpeg
  spec: {url: "http://camera/stream"}
output: {kind: stdout}
flow:
  type: sequence
  name: watch
  nodes:
    - type: service
      name: keep
      queue: {size: 2, overflow: drop_oldest}
      config: {kind: transform, spec: {parts: {image: 'body'}}}
    - type: service
      name: detect
      config:
        kind: http
        spec: {url: "http://detector/detect", forward_headers: [], headers: {Authorization: "Bearer ${DETECTOR_TOKEN:-}"}}
    - type: service
      name: ask
      config:
        kind: openai
        spec: {base_url: "http://llm/v1", model: m, api_key: "${LLM_API_KEY:-}", messages: [{role: user, content: "hi"}]}
`
	t.Setenv("DETECTOR_TOKEN", "t-1")
	t.Setenv("LLM_API_KEY", "sk-1")
	require.Empty(t, Diagnose(graphOf(t, careful)))
	assert.Empty(t, Warnings(graphOf(t, careful), []byte(careful)))
	// Without the text of the file, credentials are not looked for.
	assert.Empty(t, Warnings(graphOf(t, careful), nil))
}
