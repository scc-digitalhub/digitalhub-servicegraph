// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/dryrun"
)

// folder creates the files of a test folder: path to content.
func folder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const testGraph = `
input: {kind: http}
flow:
  type: service
  name: caption
  config:
    kind: openai
    spec:
      base_url: "http://localhost:11434/v1"
      model: gemma3
      messages:
        - role: user
          content: [{text: "Describe this picture."}, {expr: 'body'}]
      output: text
`

func testFiles(t *testing.T) map[string]string {
	t.Helper()
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewRGBA(image.Rect(0, 0, 32, 24)), nil); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"picture.jpg":   picture.String(),
		"pipeline.yaml": testGraph,
		"a-dog.json":    `{"model": "gemma3", "choices": [{"index": 0, "finish_reason": "stop", "message": {"role": "assistant", "content": "A dog on a beach."}}]}`,
	}
}

// options are the options of a dry run on the files of testFiles, in dir.
func options(dir string) dryRunOptions {
	var o dryRunOptions
	o.Input.File = filepath.Join(dir, "picture.jpg")
	o.Answers = map[string]string{"caption": filepath.Join(dir, "a-dog.json")}
	return o
}

// The dry run validates the graph, says what its nodes call and what each
// is answered with, runs the input through, and writes the trace and the
// result.
func TestDryRun_RunsTheInputThroughTheGraph(t *testing.T) {
	dir := folder(t, testFiles(t))
	graph := filepath.Join(dir, "pipeline.yaml")
	o := options(dir)
	o.Expect = `body == "A dog on a beach."`
	var out strings.Builder
	if err := dryRun(graph, nil, o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{
		graph + ": valid",
		"source: http, replies to its caller",
		"flow:   openai",
		`node "caption" calls http://localhost:11434/v1 model gemma3 (openai): answered with ` + o.Answers["caption"],
		"input: picture.jpg, image/jpeg 32x24, as the body of an HTTP request",
		"dry run: passed",
		"stand-in: received POST /v1/chat/completions, json {messages: [1] of {content, role}, model}; answered with a-dog.json",
		`result:  text "A dog on a beach."`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, out.String())
		}
	}
}

// A run that does not pass ends with an error, after the report that says
// where it failed and why.
func TestDryRun_ReportsWhatFails(t *testing.T) {
	dir := folder(t, testFiles(t))
	graph := filepath.Join(dir, "pipeline.yaml")

	o := options(dir)
	o.Expect = `body == "A cat."`
	var out strings.Builder
	err := dryRun(graph, nil, o, &out)
	if !errors.Is(err, errDryRunFailed) {
		t.Fatalf("expected the run not to pass, got %v\n%s", err, out.String())
	}
	for _, want := range []string{"dry run: FAILED", `failure: expect is false for the result: body == "A cat."`, "A dog on a beach."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, out.String())
		}
	}

	// No answer for the node the input reaches.
	o = options(dir)
	o.Answers = nil
	out.Reset()
	err = dryRun(graph, nil, o, &out)
	if !errors.Is(err, errDryRunFailed) {
		t.Fatalf("expected the run not to pass, got %v\n%s", err, out.String())
	}
	for _, want := range []string{
		`node "caption" calls http://localhost:11434/v1 model gemma3 (openai): no answer named (needed only if the input reaches it: --answer caption=<file>)`,
		`dry run: FAILED at node "caption"`,
		`failure: dry run: node "caption" calls a service, and no answer is named for it`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the output has no %q:\n%s", want, out.String())
		}
	}
}

// With --json the report is one document, and the only thing written.
func TestDryRun_JSON(t *testing.T) {
	dir := folder(t, testFiles(t))
	o := options(dir)
	o.json = true
	var out strings.Builder
	if err := dryRun(filepath.Join(dir, "pipeline.yaml"), nil, o, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	var document struct {
		Graph  string        `json:"graph"`
		Calls  []dryrun.Call `json:"calls"`
		Passed bool          `json:"passed"`
		Input  string        `json:"input"`
		Events int           `json:"events"`
		Steps  []dryrun.Step `json:"steps"`
		Result string        `json:"result"`
		Body   string        `json:"body"`
	}
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("the output is not one JSON document: %v\n%s", err, out.String())
	}
	if !document.Passed || document.Events != 1 || document.Body != "A dog on a beach." || !strings.HasSuffix(document.Graph, "pipeline.yaml") {
		t.Errorf("unexpected document:\n%s", out.String())
	}
	if len(document.Calls) != 1 || document.Calls[0].Node != "caption" || document.Calls[0].Kind != "openai" || document.Calls[0].Answer == "" {
		t.Errorf("unexpected calls: %+v", document.Calls)
	}
	if len(document.Steps) != 1 || document.Steps[0].Node != "caption" || len(document.Steps[0].StandIn) != 1 {
		t.Errorf("unexpected steps: %+v", document.Steps)
	}
}

// What cannot be run is refused with a message that says what is wrong.
func TestDryRun_RefusesWhatIsWrong(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(files map[string]string, o *dryRunOptions)
		want   string
	}{
		"a graph that is not valid": {
			func(files map[string]string, _ *dryRunOptions) {
				files["pipeline.yaml"] = strings.Replace(testGraph, "kind: openai", "kind: nothing", 1)
			},
			"pipeline.yaml: invalid:",
		},
		"no input": {
			func(_ map[string]string, o *dryRunOptions) { o.Input.File = "" },
			"a dry run needs an input: --input <file>",
		},
		"an input that is not there": {
			func(_ map[string]string, o *dryRunOptions) { o.Input.File += ".missing" },
			"input:",
		},
		"an answer for a node the graph does not have": {
			func(_ map[string]string, o *dryRunOptions) { o.Answers = map[string]string{"captions": "a-dog.json"} },
			`an answer is named for "captions", which is not a node of the graph that calls a service (those are: caption)`,
		},
		"an answer that is not there": {
			func(_ map[string]string, o *dryRunOptions) { o.Answers["caption"] += ".missing" },
			`the answer of node "caption"`,
		},
		"an expectation that is not an expression": {
			func(_ map[string]string, o *dryRunOptions) { o.Expect = "body ==" },
			"expect:",
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := testFiles(t)
			dir := t.TempDir()
			o := options(dir)
			tc.change(files, &o)
			for file, content := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var out strings.Builder
			err := dryRun(filepath.Join(dir, "pipeline.yaml"), nil, o, &out)
			if err == nil || errors.Is(err, errDryRunFailed) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected an error with %q, got %v\n%s", tc.want, err, out.String())
			}
		})
	}
}

// A dry run starts no sink of the graph and calls no service: the node that
// calls one is answered by its stand-in, though the service is there.
func TestDryRun_StartsNothingOfTheGraph(t *testing.T) {
	var called atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer service.Close()

	files := testFiles(t)
	target := filepath.Join(t.TempDir(), "out.txt")
	files["pipeline.yaml"] = strings.Replace(testGraph, "http://localhost:11434/v1", service.URL+"/v1", 1) +
		"output:\n  kind: file\n  spec:\n    file_name: \"" + filepath.ToSlash(target) + "\"\n"
	dir := folder(t, files)
	var out strings.Builder
	if err := dryRun(filepath.Join(dir, "pipeline.yaml"), nil, options(dir), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Errorf("the dry run must not create the file of a sink")
	}
	if called.Load() != 0 {
		t.Errorf("the dry run called the service %d time(s)", called.Load())
	}
}

// The options of the command line: a value per flag, a pair for those that
// name something.
func TestDryRunOptions(t *testing.T) {
	var o dryRunOptions
	for _, option := range [][2]string{
		{inputFlag, "dogs.jpg"}, {answerFlag, "detect=answers/detect.json"}, {answerFlag, "classify=a=b.json"},
		{expectFlag, "body.count == 4"}, {framesFlag, "5"}, {contentTypeFlag, "image/jpeg"},
		{headerFlag, "X-Caller=tests"}, {fieldFlag, "top_k=3"},
	} {
		if err := o.set(option[0], option[1]); err != nil {
			t.Fatalf("%s %s: %v", option[0], option[1], err)
		}
	}
	if o.Input.File != "dogs.jpg" || o.Input.Frames != 5 || o.Input.ContentType != "image/jpeg" ||
		o.Input.Headers["X-Caller"] != "tests" || o.Input.Fields["top_k"] != "3" || o.Expect != "body.count == 4" ||
		o.Answers["detect"] != "answers/detect.json" || o.Answers["classify"] != "a=b.json" {
		t.Errorf("unexpected options: %+v", o)
	}
	for _, refused := range [][2]string{
		{inputFlag, "another.jpg"}, {answerFlag, "detect=again.json"}, {answerFlag, "detect.json"},
		{answerFlag, "=detect.json"}, {framesFlag, "0"}, {framesFlag, "many"}, {headerFlag, "X-Caller"},
	} {
		if err := o.set(refused[0], refused[1]); err == nil {
			t.Errorf("%s %s must be refused", refused[0], refused[1])
		}
	}
}

// A graph that is not valid is reported as --validate reports it: every
// error, and with --json the document of --validate --json, alone.
func TestDryRun_ReportsEveryError(t *testing.T) {
	files := testFiles(t)
	files["pipeline.yaml"] = `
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
`
	dir := folder(t, files)
	graph := filepath.Join(dir, "pipeline.yaml")

	var out strings.Builder
	err := dryRun(graph, nil, options(dir), &out)
	if err == nil || strings.Count(err.Error(), graph+": invalid: ") != 2 ||
		!strings.Contains(err.Error(), `node "relabel"`) || !strings.Contains(err.Error(), "teleport") {
		t.Fatalf("expected the two errors, one per line, got %v", err)
	}

	o := options(dir)
	o.json = true
	out.Reset()
	if err := dryRun(graph, nil, o, &out); !errors.Is(err, errInvalid) {
		t.Fatalf("expected the graph to be reported as not valid, got %v", err)
	}
	var document validation
	if err := json.Unmarshal([]byte(out.String()), &document); err != nil {
		t.Fatalf("the output is not one JSON document: %v\n%s", err, out.String())
	}
	if document.Valid || document.File != graph || len(document.Diagnostics) != 2 ||
		document.Diagnostics[0].Node != "relabel" || document.Diagnostics[1].Node != "jump" {
		t.Errorf("unexpected document:\n%s", out.String())
	}
}

// The command line: the flags anywhere, and what cannot be meant refused.
func TestParseFlags(t *testing.T) {
	validate, dry, o, args, err := parseFlags([]string{"pipeline.yaml", dryRunFlag, inputFlag, "in.jpg", expectFlag + "=body == 1", "a.b=c"})
	if err != nil || validate || !dry || o.Input.File != "in.jpg" || o.Expect != "body == 1" ||
		len(args) != 2 || args[0] != "pipeline.yaml" || args[1] != "a.b=c" {
		t.Fatalf("unexpected: %v %v %+v %v %v", validate, dry, o, args, err)
	}
	for _, refused := range []struct {
		args []string
		want string
	}{
		{[]string{validateFlag, dryRunFlag, "p.yaml", inputFlag, "in.jpg"}, "--validate and --dry-run cannot be given together"},
		{[]string{validateFlag, "p.yaml", inputFlag, "in.jpg"}, "--input is an option of --dry-run"},
		{[]string{dryRunFlag, "p.yaml", expectFlag, "a", expectFlag, "b"}, "a dry run has one expectation: --expect is given twice"},
		{[]string{dryRunFlag, "p.yaml", contentTypeFlag, "image/png", contentTypeFlag + "=image/jpeg"}, "the input has one content type: --content-type is given twice"},
		{[]string{dryRunFlag, "p.yaml", framesFlag, "2", framesFlag, "3"}, "--frames is given twice"},
		{[]string{"p.yaml", jsonFlag}, "--json is an option of --validate and of --dry-run"},
		{[]string{dryRunFlag, "p.yaml", inputFlag}, "--input needs a value"},
	} {
		if _, _, _, _, err := parseFlags(refused.args); err == nil || err.Error() != refused.want {
			t.Errorf("%v: expected %q, got %v", refused.args, refused.want, err)
		}
	}
}
