// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/mjpeg"
)

// exampleRun is a dry run of a graph of examples/: an input, and for the
// nodes that call a service the answers recorded from the services of the
// example (see testdata/README.md).
type exampleRun struct {
	graph   string // under examples/
	input   string // under examples/ or testdata/
	answers map[string]string
	expect  string
}

var (
	labelReplacement = exampleRun{
		graph: "label_replacement/pipeline-media.yaml",
		// dogs.jpg: two dogs, a person, and a third dog the detector takes
		// for a cow.
		input: "examples/label_replacement/dogs.jpg",
		answers: map[string]string{
			"object-detection":     "label-replacement/detector-four-objects.json",
			"dog-breed-classifier": "label-replacement/breeds-four-breeds.json",
		},
		expect: `body.count == 4 &&
			body.replaced_detections.map(d, d.original_label) == ["person", "dog", "dog", "cow"] &&
			body.replaced_detections.map(d, d.label) == ["collie", "shetland_sheepdog", "shetland_sheepdog", "border_collie"]`,
	}
	llmTriage = exampleRun{
		graph:   "llm-triage/pipeline.yaml",
		input:   "llm-triage/charged-twice.json",
		answers: map[string]string{"classify": "llm-triage/chat-charged-twice.json"},
		expect: `body.queue == "on-call" && body.category == "billing" && body.urgent &&
			body.message == "I was charged twice this month." && body.summary != ""`,
	}
	// The picture of the label_replacement example, as a frame: one person,
	// standing. No alert is posted; the frame comes out with the person
	// drawn, at the size it came in, and the report kept next to it has the
	// person in the coordinates of the frame (the model works on 640 x 640).
	poseTriton = exampleRun{
		graph:   "pose-triton/pipeline.yaml",
		input:   "examples/label_replacement/dogs.jpg",
		answers: map[string]string{"pose": "pose-triton/pose-one-person.json", "alert": "pose-triton/alerts-received.json"},
		expect: `body.width == 1280 && body.height == 853 &&
			size(parts.report.people) == 1 &&
			parts.report.people[0].status == "upright" &&
			size(parts.report.people[0].keypoints) == 17 &&
			parts.report.people[0].box.xmax > 640.0 && parts.report.frame == "1"`,
	}
)

// run makes the dry run, after the replacements given (old, new, old, new
// ...) have been made in the text of the graph: a fault seeded in a graph
// that is otherwise the example's.
func (e exampleRun) run(t *testing.T, replacements ...string) *Report {
	t.Helper()
	examples := filepath.Join("..", "..", "examples")
	text, err := os.ReadFile(filepath.Join(examples, filepath.FromSlash(e.graph)))
	require.NoError(t, err)
	graph := string(text)
	for i := 0; i+1 < len(replacements); i += 2 {
		require.Contains(t, graph, replacements[i], "the graph of the example changed: the fault cannot be seeded")
		graph = strings.Replace(graph, replacements[i], replacements[i+1], 1)
	}
	input := filepath.Join("testdata", filepath.FromSlash(e.input))
	if rest, ok := strings.CutPrefix(e.input, "examples/"); ok {
		input = filepath.Join(examples, filepath.FromSlash(rest))
	}
	answers := map[string]string{}
	for node, file := range e.answers {
		answers[node] = filepath.Join("testdata", filepath.FromSlash(file))
	}
	report, err := Run(context.Background(), readGraph(t, graph), Options{
		Input: Input{File: input}, Answers: answers, Expect: e.expect, Timeout: 30 * time.Second,
	})
	require.NoError(t, err)
	return report
}

// Three graphs of the examples, one per way of calling a service, give the
// right result on answers recorded from their services. The graphs are the
// example files themselves: a change to an example that breaks one fails
// here.
func TestRun_ExampleGraphs(t *testing.T) {
	triage := func(input, answer, expect string) exampleRun {
		run := llmTriage
		run.input, run.answers, run.expect = "llm-triage/"+input, map[string]string{"classify": "llm-triage/" + answer}, expect
		return run
	}
	for name, example := range map[string]exampleRun{
		// Two HTTP services.
		"label-replacement": labelReplacement,
		// A model behind the OpenAI API, and a switch on its answer: one
		// run per branch.
		"llm-triage, on call":    llmTriage,
		"llm-triage, support":    triage("export-error.json", "chat-export-error.json", `body.queue == "support" && body.category == "technical" && !body.urgent`),
		"llm-triage, front desk": triage("opening-hours.json", "chat-opening-hours.json", `body.queue == "front-desk" && body.category == "information" && !body.urgent`),
		// A frame of an RTSP camera, a tensor to an Open Inference model,
		// an alert over HTTP.
		"pose-triton": poseTriton,
	} {
		t.Run(name, func(t *testing.T) {
			report := example.run(t)
			assert.True(t, report.Passed, text_(report))
		})
	}
}

// Faults seeded one at a time in the example graphs. Validation accepts
// every one of these graphs; the dry run reports each at the node where it
// is.
func TestRun_FaultsSeededInExampleGraphs(t *testing.T) {
	for name, tc := range map[string]struct {
		example      exampleRun
		replacements []string
		failedAt     string
		failure      string
	}{
		"a misspelled field of an answer": {
			labelReplacement,
			[]string{"boxes: 'body.detections.map(d, d.box)'", "boxes: 'body.detections.map(d, d.bbox)'"},
			"crop", "no such key: bbox",
		},
		"the frame not kept for the nodes after the model": {
			poseTriton,
			[]string{"image: 'body'", "unused: 'body'"},
			"pose", "no such key: image",
		},
	} {
		t.Run(name, func(t *testing.T) {
			report := tc.example.run(t, tc.replacements...)
			assert.False(t, report.Passed, text_(report))
			assert.Equal(t, tc.failedAt, report.FailedAt, text_(report))
			assert.Contains(t, text_(report), tc.failure)
		})
	}
}

// What a dry run does not see: a request the service would refuse. The
// stand-in accepts whatever it is sent, and shows it; the graph goes on with
// the recorded answer. Reading the request against the description of the
// service is left to whoever wrote the graph.
func TestRun_ARequestTheServiceWouldRefuseIsShownNotCaught(t *testing.T) {
	report := labelReplacement.run(t, `"images_b64": parts.crops,`, `"images": parts.crops,`)
	assert.True(t, report.Passed, text_(report))
	assert.Contains(t, strings.Join(step(t, report, "dog-breed-classifier").StandIn, "\n"), "json {detections: [4] of {box, index, label, score}, images: [4], original_image_b64}")
}

// A picture with nothing in it takes the graph to the classifier with an
// empty list. No answer is named for that call: the run fails there, and
// says what is missing.
func TestRun_AnExampleWithoutAnAnswerForANodeItReaches(t *testing.T) {
	example := labelReplacement
	example.input = "label-replacement/empty-wall.jpg"
	example.answers = map[string]string{"object-detection": "label-replacement/detector-nothing.json"}
	example.expect = ""
	report := example.run(t)
	assert.False(t, report.Passed)
	assert.Equal(t, "dog-breed-classifier", report.FailedAt, text_(report))
	assert.Contains(t, report.Failure, "--answer dog-breed-classifier=<file>")
}
