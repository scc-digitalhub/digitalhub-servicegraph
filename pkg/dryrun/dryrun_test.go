// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/httpclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openaiclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openinferenceclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/transform"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/wsclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/base"
)

// drawing returns a picture of the given size.
func drawing(width, height int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 3), uint8(y * 5), 120, 255})
		}
	}
	return img
}

// picture returns a JPEG of the given size.
func picture(t *testing.T, width, height int) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, jpeg.Encode(&out, drawing(width, height), nil))
	return out.String()
}

// recording returns a WAV file: 16-bit mono PCM at the given rate, a tone
// when loud and silence otherwise.
func recording(rate, frames int, loud bool) string {
	pcm := make([]byte, 2*frames)
	if loud {
		for i := 0; i < frames; i++ {
			if (i/20)%2 == 0 {
				pcm[2*i+1] = 0x40
			} else {
				pcm[2*i+1] = 0xC0
			}
		}
	}
	return string(payload.WAV(payload.NewPCM(pcm, rate, 16, 1, "lpcm")))
}

// write writes the files into a folder of their own, and returns it.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	return dir
}

// readGraph reads a graph as the application does.
func readGraph(t *testing.T, yaml string) *model.Graph {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	graph, err := reader.ReadYAML(strings.NewReader(yaml))
	require.NoError(t, err)
	return graph
}

// try runs a graph on an input. The input and the answers are names of
// files, written from files into a folder of their own.
func try(t *testing.T, graph string, files map[string]string, options Options) (*Report, error) {
	t.Helper()
	dir := write(t, files)
	options.Input.File = filepath.Join(dir, options.Input.File)
	answers := map[string]string{}
	for node, file := range options.Answers {
		answers[node] = filepath.Join(dir, file)
	}
	options.Answers = answers
	if options.Timeout == 0 {
		options.Timeout = 20 * time.Second
	}
	return Run(context.Background(), readGraph(t, graph), options)
}

// run is try for a run that can be made.
func run(t *testing.T, graph string, files map[string]string, options Options) *Report {
	t.Helper()
	report, err := try(t, graph, files, options)
	require.NoError(t, err)
	return report
}

func text_(report *Report) string {
	var out strings.Builder
	WriteReport(&out, report)
	return out.String()
}

func step(t *testing.T, report *Report, node string) Step {
	t.Helper()
	for _, step := range report.Steps {
		if step.Node == node {
			return step
		}
	}
	require.Failf(t, "no step", "the input did not reach node %q:\n%s", node, text_(report))
	return Step{}
}

// ─── A service called over HTTP ──────────────────────────────────────────────

const detectorGraph = `
input: {kind: http}
flow:
  type: sequence
  name: detections
  nodes:
    - type: service
      name: keep-image
      config: {kind: transform, spec: {parts: {image: 'body'}}}
    - type: service
      name: detect
      config:
        kind: http
        spec:
          url: "http://detector:8081/detect"
          params: {threshold: "0.4"}
          forward_headers: []
    - type: service
      name: reply
      config:
        kind: transform
        spec:
          expr: |
            {"count": size(body.detections), "labels": body.detections.map(d, d.label), "width": parts.image.width}
`

func detectorFiles(t *testing.T) map[string]string {
	return map[string]string{
		"picture.jpg": picture(t, 64, 48),
		"two.json":    `{"detections": [{"label": "dog", "score": 0.9, "box": [1, 2, 30, 40]}, {"label": "cat", "score": 0.7, "box": [5, 6, 20, 30]}]}`,
		"none.json":   `{"detections": []}`,
	}
}

// The input goes through the graph, the service is replaced by a stand-in
// that answers with the file named for the node, and the report has the
// trace, what the stand-in received, and the result.
func TestRun_OneInputThroughTheGraph(t *testing.T) {
	report := run(t, detectorGraph, detectorFiles(t), Options{
		Input:   Input{File: "picture.jpg"},
		Answers: map[string]string{"detect": "two.json"},
	})
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, "picture.jpg, image/jpeg 64x48, as the body of an HTTP request", report.Input)
	assert.Equal(t, 1, report.Events)
	assert.Equal(t, 1, report.Results)

	names := make([]string, len(report.Steps))
	for i, step := range report.Steps {
		names[i] = step.Node
	}
	assert.Equal(t, []string{"detections", "keep-image", "detect", "reply"}, names)
	assert.Equal(t, "image/jpeg 64x48", report.Steps[1].In)
	assert.Equal(t, "image/jpeg 64x48, parts: image", report.Steps[1].Out)
	assert.Equal(t, "json {detections: [2] of {box, label, score}}, parts: image", report.Steps[2].Out)
	assert.Equal(t, []string{"received POST /detect?threshold=0.4, image/jpeg 64x48; answered with two.json"}, report.Steps[2].StandIn)
	assert.Equal(t, "json {count, labels: [2], width}, parts: image", report.Result)
	assert.JSONEq(t, `{"count": 2, "labels": ["dog", "cat"], "width": 64}`, report.Body)

	// Another answer, another result.
	report = run(t, detectorGraph, detectorFiles(t), Options{
		Input:   Input{File: "picture.jpg"},
		Answers: map[string]string{"detect": "none.json"},
		Expect:  `body.count == 0 && body.labels == []`,
	})
	assert.True(t, report.Passed, text_(report))
}

// The trace names the headers a node sends besides the usual ones, without
// their values: what it was configured to send, and what it forwards of the
// caller's. That is how forward_headers is checked.
func TestRun_TheTraceNamesTheHeadersSent(t *testing.T) {
	input := Input{File: "picture.jpg", Headers: map[string]string{"Authorization": "Bearer of-the-caller", "X-Tenant": "acme"}}
	answers := map[string]string{"detect": "two.json"}
	sent := func(graph string) string {
		report := run(t, graph, detectorFiles(t), Options{Input: input, Answers: answers})
		require.True(t, report.Passed, text_(report))
		return strings.Join(step(t, report, "detect").StandIn, "\n")
	}

	// forward_headers: [] sends nothing of the caller's.
	nothing := sent(detectorGraph)
	assert.NotContains(t, nothing, "headers:")

	// Left out, everything is forwarded, credentials included.
	everything := sent(strings.Replace(detectorGraph, "          forward_headers: []\n", "", 1))
	assert.Contains(t, everything, "headers: Authorization, X-Tenant;")
	assert.NotContains(t, everything, "of-the-caller")

	// A list forwards those names, and the configured headers are sent.
	chosen := sent(strings.Replace(detectorGraph, "forward_headers: []", "forward_headers: [\"X-Tenant\"]\n          headers: {X-Api-Key: \"k\"}", 1))
	assert.Contains(t, chosen, "headers: X-Api-Key, X-Tenant;")
}

// The report keeps the body of a request when it is text: where the value
// of a field or the text of a prompt is read. The text form leaves it out.
func TestRun_TheReportKeepsTheBodiesOfTheRequests(t *testing.T) {
	report := run(t, chatGraph, chatFiles(t), Options{Input: Input{File: "picture.jpg"}, Answers: map[string]string{"inspect": "damaged.json"}})
	require.True(t, report.Passed, text_(report))
	require.Len(t, report.Steps[0].Sent, 1)
	body := report.Steps[0].Sent[0]
	assert.Contains(t, body, `"model":"gemma3"`)
	assert.Contains(t, body, `Is the parcel damaged?`)
	assert.Contains(t, body, `data:image/jpeg;base64,`)
	assert.LessOrEqual(t, len(body), 2100)
	assert.NotContains(t, text_(report), "Is the parcel damaged?")

	// A picture sent as it is has no text to keep.
	report = run(t, detectorGraph, detectorFiles(t), Options{Input: Input{File: "picture.jpg"}, Answers: map[string]string{"detect": "two.json"}})
	assert.Empty(t, step(t, report, "detect").Sent)
}

// Without an expectation a run passes when the graph does not fail; with
// one, the result must satisfy it.
func TestRun_TheResultIsCheckedWithTheExpectation(t *testing.T) {
	options := Options{Input: Input{File: "picture.jpg"}, Answers: map[string]string{"detect": "two.json"}}

	options.Expect = `body.count == 2 && body.labels == ["dog", "cat"] && body.width == 64`
	report := run(t, detectorGraph, detectorFiles(t), options)
	assert.True(t, report.Passed, text_(report))

	options.Expect = `body.count == 3`
	report = run(t, detectorGraph, detectorFiles(t), options)
	assert.False(t, report.Passed)
	assert.Equal(t, "expect is false for the result: body.count == 3", report.Failure)
	assert.Empty(t, report.FailedAt)
	assert.Contains(t, text_(report), `{"count":2,"labels":["dog","cat"],"width":64}`)

	options.Expect = `body.count ==`
	_, err := try(t, detectorGraph, detectorFiles(t), options)
	require.ErrorContains(t, err, "expect:")
}

// A node that calls a service and has no answer fails when the input
// reaches it, and the failure says how to give one.
func TestRun_ANodeWithoutAnAnswerFailsWhenReached(t *testing.T) {
	report := run(t, detectorGraph, detectorFiles(t), Options{Input: Input{File: "picture.jpg"}})
	assert.False(t, report.Passed)
	assert.Equal(t, "detect", report.FailedAt)
	assert.Contains(t, report.Failure, `node "detect" calls a service, and no answer is named for it`)
	assert.Contains(t, report.Failure, "--answer detect=<file>")
	assert.Equal(t, []string{"received POST /detect?threshold=0.4, image/jpeg 64x48; no answer to give"}, step(t, report, "detect").StandIn)

	// A node the input does not reach needs none.
	branches := `
input: {kind: http}
flow:
  type: switch
  name: route
  nodes:
    - type: service
      name: ask
      when: 'body.ask'
      config: {kind: http, spec: {url: "http://elsewhere/ask"}}
    - type: service
      name: answer
      config: {kind: transform, spec: {expr: '{"answered": true}'}}
`
	report = run(t, branches, map[string]string{"no.json": `{"ask": false}`}, Options{Input: Input{File: "no.json"}, Expect: "body.answered"})
	assert.True(t, report.Passed, text_(report))
}

// An answer is named for a node of the graph that calls a service; one that
// cannot be read is an error of the run, not of the graph.
func TestRun_AnswersAreForTheNodesThatCall(t *testing.T) {
	options := Options{Input: Input{File: "picture.jpg"}, Answers: map[string]string{"detector": "two.json"}}
	_, err := try(t, detectorGraph, detectorFiles(t), options)
	require.ErrorContains(t, err, `an answer is named for "detector", which is not a node of the graph that calls a service (those are: detect)`)

	options.Answers = map[string]string{"detect": "missing.json"}
	_, err = try(t, detectorGraph, detectorFiles(t), options)
	require.ErrorContains(t, err, `the answer of node "detect"`)

	options = Options{Input: Input{File: "missing.jpg"}}
	_, err = try(t, detectorGraph, detectorFiles(t), options)
	require.ErrorContains(t, err, "input:")

	calls, err := Calls(readGraph(t, detectorGraph), map[string]string{"detect": "two.json"})
	require.NoError(t, err)
	require.Len(t, calls, 1)
	assert.Equal(t, "detect", calls[0].Node)
	assert.Equal(t, "http", calls[0].Kind)
	assert.Equal(t, "http://detector:8081/detect", calls[0].Address)
	assert.Equal(t, "two.json", calls[0].Answer)
}

// What a graph gets wrong after a service shows on the answer of that
// service, at the node that got it wrong.
func TestRun_FaultsAreReportedAtTheirNode(t *testing.T) {
	for name, tc := range map[string]struct{ old, new, failedAt, failure string }{
		"a misspelled field of the answer": {
			"body.detections.map(d, d.label)", "body.detections.map(d, d.name)",
			"reply", "no such key: name",
		},
		"the picture not kept for a later node": {
			"parts: {image: 'body'}", "parts: {picture: 'body'}",
			"reply", "no such key: image",
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, detectorGraph, tc.old)
			report := run(t, strings.Replace(detectorGraph, tc.old, tc.new, 1), detectorFiles(t), Options{
				Input:   Input{File: "picture.jpg"},
				Answers: map[string]string{"detect": "two.json"},
			})
			assert.False(t, report.Passed, text_(report))
			assert.Equal(t, tc.failedAt, report.FailedAt, text_(report))
			assert.Contains(t, text_(report), tc.failure)
			assert.Contains(t, text_(report), `dry run: FAILED at node "reply"`)
		})
	}
}

// A run that is meant to fail says so by testing the status. Any other
// expectation is about a result, and does not pass on an error event, even
// when the expression holds for the body of the error.
func TestRun_AFailureIsExpectedByTestingTheStatus(t *testing.T) {
	broken := strings.Replace(detectorGraph, "d.label", "d.name", 1)
	options := Options{Input: Input{File: "picture.jpg"}, Answers: map[string]string{"detect": "two.json"}}

	options.Expect = `status == 422`
	report := run(t, broken, detectorFiles(t), options)
	assert.True(t, report.Passed, text_(report))
	assert.Empty(t, report.FailedAt)

	options.Expect = `size(body) > 0`
	report = run(t, broken, detectorFiles(t), options)
	assert.False(t, report.Passed)
	assert.Contains(t, report.Failure, "the graph failed (status 422)")
}

// A node inside a foreach is called once per element: the trace counts the
// events, and says once what the stand-in did every time.
func TestRun_NodesOfAForeachAreCounted(t *testing.T) {
	graph := `
input: {kind: http}
flow:
  type: sequence
  nodes:
    - type: service
      name: three
      config: {kind: transform, spec: {parts: {pictures: '[body, body, body]'}}}
    - type: foreach
      name: each
      config: {spec: {items: 'parts.pictures'}}
      nodes:
        - type: service
          name: detect
          config: {kind: http, spec: {url: "http://detector:8081/detect", forward_headers: [], num_instances: 3}}
    - type: service
      name: reply
      config: {kind: transform, spec: {expr: '{"count": size(body)}'}}
`
	report := run(t, graph, detectorFiles(t), Options{
		Input:   Input{File: "picture.jpg"},
		Answers: map[string]string{"detect": "two.json"},
		Expect:  "body.count == 3",
	})
	require.True(t, report.Passed, text_(report))
	detect := step(t, report, "detect")
	assert.Equal(t, 3, detect.Count)
	assert.Equal(t, []string{"received POST /detect, image/jpeg 64x48; answered with two.json (3 times)"}, detect.StandIn)
}

// ─── A model behind the Open Inference Protocol ─────────────────────────────

const modelGraph = `
input: {kind: http}
flow:
  type: sequence
  name: classify
  nodes:
    - type: service
      name: to-tensor
      config:
        kind: media
        spec:
          ops:
            - resize: {width: 32, height: 32}
            - to_tensor: {name: "input__0", layout: "NCHW", scale: 0.00392156862745098}
    - type: service
      name: model
      config:
        kind: openinference
        spec:
          address: "triton:8001"
          model_name: classifier
          input_tensor_spec:
            - {name: "input__0", datatype: "FP32", shape: [-1, 3, 32, 32]}
          output_tensor_spec:
            - {name: "scores", datatype: "FP32", shape: [-1, 3]}
          output_expr: |
            cel.bind(d, body.outputs[0].data,
              {"best": lists.range(size(d)).sortBy(i, -d[i])[0], "shape": parts.scores.shape})
`

func modelFiles(t *testing.T) map[string]string {
	return map[string]string{
		"picture.jpg": picture(t, 64, 48),
		"cat.json":    `{"model_name": "classifier", "outputs": [{"name": "scores", "datatype": "FP32", "shape": [1, 3], "data": [0.1, 0.8, 0.1]}]}`,
		"other.json":  `{"scores": [0.1, 0.8, 0.1]}`,
	}
}

// The stand-in of a model answers with the tensors of the answer file, over
// gRPC and over REST, and shows the tensors it was sent.
func TestRun_AModelAnswersWithTheTensorsOfItsFile(t *testing.T) {
	options := Options{
		Input:   Input{File: "picture.jpg"},
		Answers: map[string]string{"model": "cat.json"},
		Expect:  "body.best == 1 && body.shape == [1, 3]",
	}
	report := run(t, modelGraph, modelFiles(t), options)
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, "tensor input__0 FP32 [1 3 32 32]", step(t, report, "to-tensor").Out)
	assert.Equal(t, []string{`received model "classifier", inputs: input__0 FP32 [1 3 32 32], over gRPC; answered with cat.json`}, step(t, report, "model").StandIn)

	rest := strings.Replace(modelGraph, "model_name: classifier", "model_name: classifier\n          protocol: rest", 1)
	report = run(t, rest, modelFiles(t), options)
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, []string{`received model "classifier", inputs: input__0 FP32 [1 3 32 32], over REST; answered with cat.json`}, step(t, report, "model").StandIn)

	// Without an answer the node fails, on either transport.
	for _, graph := range []string{modelGraph, rest} {
		report = run(t, graph, modelFiles(t), Options{Input: Input{File: "picture.jpg"}})
		assert.False(t, report.Passed)
		assert.Equal(t, "model", report.FailedAt, text_(report))
		assert.Contains(t, report.Failure, "--answer model=<file>")
	}

	// The answer of a model is the document of the protocol.
	options.Answers = map[string]string{"model": "other.json"}
	_, err := try(t, modelGraph, modelFiles(t), options)
	require.ErrorContains(t, err, `the answer of node "model"`)
	require.ErrorContains(t, err, "has no outputs")
}

// ─── A model behind the OpenAI API ───────────────────────────────────────────

const chatGraph = `
input: {kind: http}
flow:
  type: service
  name: inspect
  config:
    kind: openai
    spec:
      base_url: "http://ollama:11434/v1"
      model: gemma3
      params:
        response_format:
          type: json_schema
          json_schema: {name: inspection, schema: {type: object, properties: {reason: {type: string}, damaged: {type: boolean}}}}
      messages:
        - role: user
          content: [{text: "Is the parcel damaged?"}, {expr: 'body'}]
      output: json
`

func chatFiles(t *testing.T) map[string]string {
	return map[string]string{
		"picture.jpg": picture(t, 64, 48),
		"damaged.json": `{"id": "chatcmpl-1", "object": "chat.completion", "model": "gemma3",
			"choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant",
			"content": "{\"reason\": \"a corner is crushed\", \"damaged\": true}"}}],
			"usage": {"prompt_tokens": 280, "completion_tokens": 18, "total_tokens": 298}}`,
	}
}

// An OpenAI server is an HTTP server: its stand-in answers the operation
// the node calls with the document of the answer file.
func TestRun_AnOpenAINodeIsAnsweredWithItsFile(t *testing.T) {
	options := Options{
		Input:   Input{File: "picture.jpg"},
		Answers: map[string]string{"inspect": "damaged.json"},
		Expect:  `body.damaged && body.reason != ""`,
	}
	report := run(t, chatGraph, chatFiles(t), options)
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, "json {damaged, reason}", report.Result)
	require.Len(t, report.Steps[0].StandIn, 1)
	assert.Contains(t, report.Steps[0].StandIn[0], "received POST /v1/chat/completions, json {messages: [1] of {content, role}, model, response_format:")
	assert.Contains(t, report.Steps[0].StandIn[0], "answered with damaged.json")

	// A streamed request is answered whole, which the node reads as it is.
	streamed := strings.Replace(chatGraph, "model: gemma3", "model: gemma3\n      stream: true", 1)
	report = run(t, streamed, chatFiles(t), options)
	require.True(t, report.Passed, text_(report))
}

// An upload goes to the transcription operation as a form, which the
// stand-in describes by its fields.
func TestRun_AnOpenAINodeUploadsAFile(t *testing.T) {
	graph := `
input: {kind: http}
flow:
  type: service
  name: transcribe
  config:
    kind: openai
    spec:
      base_url: "http://ollama:11434/v1"
      operation: transcription
      model: gemma3
      param_exprs: {file: 'body'}
      output: text
`
	files := map[string]string{"hello.wav": recording(16000, 1600, true), "hello.json": `{"text": "Hello there."}`}
	report := run(t, graph, files, Options{
		Input:   Input{File: "hello.wav"},
		Answers: map[string]string{"transcribe": "hello.json"},
		Expect:  `body == "Hello there."`,
	})
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, []string{"received POST /v1/audio/transcriptions, a form {file (a file), model}; answered with hello.json"}, report.Steps[0].StandIn)
}

// ─── A service called over a WebSocket ───────────────────────────────────────

// The stand-in of a WebSocket service answers every message with the file
// of the node.
func TestRun_AWebSocketNodeIsAnsweredPerMessage(t *testing.T) {
	graph := `
input: {kind: http}
flow:
  type: sequence
  nodes:
    - type: service
      name: ask
      config: {kind: websocket, spec: {url: "ws://elsewhere:9000/session", msg_type: 1}}
    - type: service
      name: reply
      config: {kind: transform, spec: {expr: '{"heard": body.text}'}}
`
	files := map[string]string{"question.json": `{"say": "hello"}`, "heard.json": `{"text": "hello"}`}
	report := run(t, graph, files, Options{
		Input:   Input{File: "question.json"},
		Answers: map[string]string{"ask": "heard.json"},
		Expect:  `body.heard == "hello"`,
	})
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, []string{"received a text message, json {say}; answered with heard.json"}, step(t, report, "ask").StandIn)

	// A socket has no status to refuse with: the run says why nothing came.
	report = run(t, graph, files, Options{Input: Input{File: "question.json"}})
	assert.False(t, report.Passed)
	assert.Equal(t, "ask", report.FailedAt, text_(report))
	assert.Contains(t, report.Failure, "--answer ask=<file>")
}

// ─── The input, as each source delivers it ───────────────────────────────────

func describing(source, sink, expr string) string {
	return "input: " + source + "\n" + sink +
		"flow:\n  type: service\n  name: describe\n  config:\n    kind: transform\n    spec:\n      expr: '" + expr + "'\n"
}

func TestRun_TheInputIsWhatTheSourceWouldEmit(t *testing.T) {
	const stdout = "output: {kind: stdout}\n"
	for name, tc := range map[string]struct {
		graph, file, content string
		input                Input
		expect, delivered    string
	}{
		"a frame of an MJPEG stream": {
			describing(`{kind: mjpeg, spec: {url: "http://camera/stream"}}`, stdout, `{"width": body.width, "frame": origin.headers["x-frame-number"]}`),
			"frame.jpg", "jpeg", Input{},
			`body.width == 64 && body.frame == "1"`, "frame.jpg, image/jpeg 64x48, as 1 frame(s) of an MJPEG stream",
		},
		"a frame of an RTSP camera": {
			describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: video}}`, stdout, `{"width": body.width, "height": body.height}`),
			"frame.jpg", "jpeg", Input{},
			`body.width == 64 && body.height == 48`, "frame.jpg, image/jpeg 64x48, as 1 frame(s) of an RTSP video stream",
		},
		"a picture that is not a JPEG, as a frame": {
			describing(`{kind: mjpeg, spec: {url: "http://camera/stream"}}`, stdout, `{"width": body.width, "type": content_type}`),
			"frame.png", "png", Input{},
			`body.width == 64 && body.type == "image/jpeg"`, "frame.png, image/jpeg 64x48, as 1 frame(s) of an MJPEG stream",
		},
		"RTSP audio": {
			describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: audio}}`, stdout, `{"rate": body.sample_rate, "seconds": body.duration, "header": origin.headers["x-audio-sample-rate"]}`),
			"sound.wav", "wav", Input{},
			`body.rate == 8000 && body.seconds == 0.5 && body.header == "8000"`, "sound.wav, audio 8000 Hz, 16 bit, 1 channel(s), 0.50 s, as 1 chunk(s) of an RTSP audio stream",
		},
		"a WebSocket message": {
			describing(`{kind: websocket}`, "", `{"kind": body.kind}`),
			"message.json", "json", Input{},
			`body.kind == "ping"`, "message.json, json {kind}, as a text WebSocket message",
		},
		"an HTTP request with a header and a query field": {
			describing(`{kind: http}`, "", `{"kind": body.kind, "top": origin.fields.top_k, "caller": headers["x-caller"], "type": content_type}`),
			"message.json", "json", Input{Fields: map[string]string{"top_k": "3"}, Headers: map[string]string{"X-Caller": "tests"}},
			`body.kind == "ping" && body.top == "3" && body.caller == "tests" && body.type == "application/json"`, "message.json, json {kind}, as the body of an HTTP request",
		},
		"an HTTP request with a content type of its own": {
			describing(`{kind: http}`, "", `{"type": content_type}`),
			"message.json", "json", Input{ContentType: "application/vnd.ping+json"},
			`body.type == "application/vnd.ping+json"`, "message.json, json {kind}, as the body of an HTTP request",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var png_ bytes.Buffer
			require.NoError(t, png.Encode(&png_, drawing(64, 48)))
			content := map[string]string{"jpeg": picture(t, 64, 48), "png": png_.String(), "wav": recording(8000, 4000, true), "json": `{"kind": "ping"}`}[tc.content]
			tc.input.File = tc.file
			report := run(t, tc.graph, map[string]string{tc.file: content}, Options{Input: tc.input, Expect: tc.expect})
			require.True(t, report.Passed, text_(report))
			assert.Equal(t, tc.delivered, report.Input)
		})
	}
}

// A picture stands for a frame of the camera, as many times as asked: every
// frame goes through the graph, and every result is checked.
func TestRun_APictureIsRepeatedAsFrames(t *testing.T) {
	graph := describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: video}}`, "output: {kind: stdout}\n",
		`{"frame": origin.headers["x-frame-number"]}`)
	files := map[string]string{"frame.jpg": picture(t, 64, 48)}

	report := run(t, graph, files, Options{Input: Input{File: "frame.jpg", Frames: 4}})
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, 4, report.Events)
	assert.Equal(t, 4, report.Results)
	assert.Equal(t, 4, report.Steps[0].Count)
	assert.Contains(t, text_(report), "(4 events; the first is shown)")
	assert.Contains(t, text_(report), "events:  4 in, 4 result(s), of which 0 error(s)")

	// The first result that does not satisfy the expectation is the one shown.
	report = run(t, graph, files, Options{Input: Input{File: "frame.jpg", Frames: 4}, Expect: `body.frame != "3"`})
	assert.False(t, report.Passed)
	assert.Contains(t, report.Failure, "result 3 of 4: expect is false")
	assert.JSONEq(t, `{"frame": "3"}`, report.Body)
}

// An audio file is cut as the source cuts a stream: in chunks of
// audio_chunk_size bytes when the source sets one.
func TestRun_AudioIsDeliveredInTheChunksOfTheSource(t *testing.T) {
	// One second at 8 kHz, 16 bit: 16000 bytes, in chunks of 4000.
	graph := describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: audio, audio_chunk_size: 4000, audio_max_size: 64000}}`,
		"output: {kind: stdout}\n", `{"seconds": body.duration}`)
	report := run(t, graph, map[string]string{"sound.wav": recording(8000, 8000, true)}, Options{
		Input:  Input{File: "sound.wav"},
		Expect: "body.seconds == 0.25",
	})
	require.True(t, report.Passed, text_(report))
	assert.Equal(t, 4, report.Events)
	assert.Equal(t, 4, report.Results)
	assert.Contains(t, report.Input, "as 4 chunk(s) of an RTSP audio stream")
}

// A node may drop an event (audio without speech): there is then no result,
// and the run says so instead of waiting.
func TestRun_ADroppedEventIsReported(t *testing.T) {
	graph := `
input: {kind: rtsp, spec: {url: "rtsp://camera/live", media_type: audio}}
output: {kind: stdout}
flow:
  type: service
  name: speech
  config: {kind: media, spec: {ops: [{vad: {min_speech_ms: 100}}]}}
`
	report := run(t, graph, map[string]string{"silence.wav": recording(8000, 4000, false)}, Options{Input: Input{File: "silence.wav"}})
	assert.False(t, report.Passed)
	assert.Contains(t, report.Failure, "the graph emitted nothing for the input")
	assert.Contains(t, text_(report), "nothing: the event was dropped")
}

// ─── Video and compressed audio, which ffmpeg reads ──────────────────────────

// clip makes a video of the given number of frames, with a tone, in dir.
func clip(t *testing.T, dir string, frames int) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	path := filepath.Join(dir, "clip.mp4")
	out, err := exec.Command(ffmpeg, "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=8000",
		"-t", fmt.Sprintf("%.1f", float64(frames)/10),
		"-c:v", "mpeg4", "-c:a", "aac", path).CombinedOutput()
	require.NoError(t, err, string(out))
	return path
}

func TestRun_AVideoIsDeliveredAsItsFrames(t *testing.T) {
	video := clip(t, t.TempDir(), 12)
	frames := func(source string, input Input) *Report {
		input.File = video
		report, err := Run(context.Background(), readGraph(t, describing(source, "output: {kind: stdout}\n",
			`{"width": body.width, "frame": origin.headers["x-frame-number"]}`)), Options{Input: input, Expect: "body.width == 160", Timeout: 20 * time.Second})
		require.NoError(t, err)
		require.True(t, report.Passed, text_(report))
		return report
	}

	// The first frames, as many as asked, or DefaultFrames.
	report := frames(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: video}}`, Input{Frames: 5})
	assert.Equal(t, 5, report.Events)
	assert.Equal(t, 5, report.Results)
	assert.Equal(t, "clip.mp4, a video, as its first 5 frame(s) (image/jpeg 160x120) of an RTSP video stream", report.Input)

	report = frames(`{kind: mjpeg, spec: {url: "http://camera/stream"}}`, Input{})
	assert.Equal(t, DefaultFrames, report.Events)

	// One frame out of frame_interval, as the source keeps them: 12 frames
	// give 3 at an interval of 4, however many are asked for.
	report = frames(`{kind: mjpeg, spec: {url: "http://camera/stream", frame_interval: 4}}`, Input{Frames: 8})
	assert.Equal(t, 3, report.Events)
	assert.Contains(t, report.Input, "as 3 frame(s), one out of 4")
}

func TestRun_TheSoundOfAVideoIsDeliveredAsAudio(t *testing.T) {
	video := clip(t, t.TempDir(), 10)
	graph := describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: audio}}`, "output: {kind: stdout}\n",
		`{"rate": body.sample_rate, "bits": body.bit_depth}`)
	report, err := Run(context.Background(), readGraph(t, graph), Options{Input: Input{File: video}, Expect: "body.rate == 8000 && body.bits == 16", Timeout: 20 * time.Second})
	require.NoError(t, err)
	require.True(t, report.Passed, text_(report))
}

// Without ffmpeg a video cannot be read, and the error says what to give in
// its place.
func TestRun_WithoutFFmpegAPictureOrAWAVFileIsNeeded(t *testing.T) {
	dir := write(t, map[string]string{"clip.mp4": "not a picture, and not read without ffmpeg"})
	t.Setenv("PATH", t.TempDir())
	input := Input{File: filepath.Join(dir, "clip.mp4")}

	_, err := Run(context.Background(), readGraph(t, describing(`{kind: mjpeg, spec: {url: "http://camera/stream"}}`, "output: {kind: stdout}\n", "body")), Options{Input: input})
	require.ErrorContains(t, err, "reading a video needs ffmpeg, which is not in PATH")
	require.ErrorContains(t, err, "give a picture")

	_, err = Run(context.Background(), readGraph(t, describing(`{kind: rtsp, spec: {url: "rtsp://camera/live", media_type: audio}}`, "output: {kind: stdout}\n", "body")), Options{Input: input})
	require.ErrorContains(t, err, "reading other audio needs ffmpeg, which is not in PATH")
	require.ErrorContains(t, err, "give a WAV file")
}
