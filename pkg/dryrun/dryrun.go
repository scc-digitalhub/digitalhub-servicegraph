// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package dryrun runs a graph on one input without anything of its
// surroundings: no source is started, no sink, and no service is called.
//
// The input is a file, delivered as the source of the graph would deliver
// it: the body of an HTTP request, a WebSocket message, the frames of a
// camera, the chunks of an audio stream. Every node that calls a service is
// pointed at a stand-in, a server on a loopback port that answers with the
// content of a file named for that node; a node without one fails when the
// input reaches it. The nodes themselves are not changed: they build, send
// and read as they do in production.
//
// A dry run says whether the flow fails on that input, shows what entered
// and left every node, and can check the result against an expression. It
// does not check what the graph sends to its services: the stand-ins show
// the requests they received, and accept them all.
package dryrun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/app"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
)

// DefaultTimeout is the time a dry run may take once its input is ready.
const DefaultTimeout = 60 * time.Second

// maxBody is how much of the body of a result a report carries.
const maxBody = 2000

// Options are what a dry run is given besides the graph.
type Options struct {
	// Input is what goes through the graph.
	Input Input
	// Answers names, for the nodes that call a service, the file each is
	// answered with: node name → file.
	Answers map[string]string
	// Expect is an expression every result must satisfy, over the variables
	// of an event (body, parts, status ...). Empty: the run passes when the
	// graph does not fail.
	Expect string
	// Timeout is the time the run may take. Zero: DefaultTimeout.
	Timeout time.Duration
}

// Call is a node of a graph that calls a service.
type Call struct {
	// Node is the name of the node.
	Node string `json:"node"`
	// Kind is its kind: http, openai, openinference, websocket.
	Kind string `json:"kind"`
	// Address is what it calls.
	Address string `json:"address"`
	// Answer is the file it is answered with in the dry run; empty when
	// none was named.
	Answer string `json:"answer,omitempty"`

	node *model.Node
}

// Calls returns the nodes of a graph that call a service, in the order of
// the graph, each with the answer named for it. An answer named for a node
// that is not one of them is an error.
func Calls(graph *model.Graph, answers map[string]string) ([]Call, error) {
	var calls []Call
	if graph.Flow != nil {
		model.AssignLabels(graph.Flow)
		var walk func(node *model.Node)
		walk = func(node *model.Node) {
			if node.Type == model.Service {
				if address, calling := addressOf(node); calling {
					calls = append(calls, Call{Node: node.Label(), Kind: node.Config.Kind, Address: address, node: node})
				}
			}
			for i := range node.Nodes {
				walk(&node.Nodes[i])
			}
		}
		walk(graph.Flow)
	}
	known := map[string]bool{}
	for i := range calls {
		known[calls[i].Node] = true
		calls[i].Answer = answers[calls[i].Node]
	}
	var unknown []string
	for name := range answers {
		if !known[name] {
			unknown = append(unknown, fmt.Sprintf("%q", name))
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		names := make([]string, len(calls))
		for i, call := range calls {
			names[i] = call.Node
		}
		return calls, fmt.Errorf("an answer is named for %s, which is not a node of the graph that calls a service (those are: %s)",
			strings.Join(unknown, ", "), orNone(names))
	}
	return calls, nil
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// addressOf returns what a service node calls, and whether it calls a
// service at all (transform and media nodes do not).
func addressOf(node *model.Node) (string, bool) {
	spec := node.Config.Spec
	switch node.Config.Kind {
	case "http", "websocket":
		return text(spec["url"]), true
	case "openinference":
		return strings.TrimSpace(text(spec["address"]) + " model " + text(spec["model_name"])), true
	case "openai":
		return strings.TrimSpace(text(spec["base_url"]) + " model " + text(spec["model"])), true
	}
	return "", false
}

// text returns a setting as text: a number written without quotes in the
// YAML is still an address or a name.
func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	}
	return fmt.Sprint(value)
}

// Report is what happened in a dry run.
type Report struct {
	Passed bool `json:"passed"`
	// Failure says why the run did not pass.
	Failure string `json:"failure,omitempty"`
	// FailedAt is the node the failure is attributed to, when it is one.
	FailedAt string `json:"failed_at,omitempty"`
	// Input says what the input is and how it was delivered.
	Input string `json:"input"`
	// Events is the number of events the input made; Results the number the
	// graph emitted for them, of which Errors are error events.
	Events  int `json:"events"`
	Results int `json:"results"`
	Errors  int `json:"errors"`
	// Steps are the nodes the input went through, in the order it reached
	// them.
	Steps []Step `json:"steps"`
	// Result describes one result: the first that failed, or the first.
	// Body is its body when that is text (JSON on one line), cut at 2000
	// bytes.
	Result string `json:"result,omitempty"`
	Body   string `json:"body,omitempty"`
	// Notes are what there is to say that is not a failure.
	Notes []string `json:"notes,omitempty"`
}

// Step is one node of a dry run: what went in and what came out.
type Step struct {
	Node string `json:"node"`
	// Kind is the kind of a service node (http, media ...), or the type of
	// a composite one (switch, ensemble ...).
	Kind string `json:"kind"`
	// In and Out describe the events that entered and left the node. A node
	// may see several (the frames of the input, the elements of a foreach):
	// the first is described, and Count says how many there were.
	In    string `json:"in,omitempty"`
	Out   string `json:"out,omitempty"`
	Count int    `json:"count,omitempty"`
	// StandIn is what the stand-in of the node's service received and
	// answered.
	StandIn []string `json:"stand_in,omitempty"`
	// Sent holds the bodies of the first requests the node sent, when they
	// are text (JSON on one line), each cut at 2000 bytes: where the value
	// of a field or the text of a prompt is read. The text report leaves
	// them out.
	Sent []string `json:"sent,omitempty"`
	// Error is the error the node produced.
	Error string `json:"error,omitempty"`
}

// Run runs the input through the graph and returns what happened. The graph
// is changed (its service nodes are pointed at the stand-ins), so it must be
// one read for this run. An error is returned for what is not the graph's
// doing: an input or an answer that cannot be read, an expectation that is
// not an expression. What goes wrong in the graph is in the report.
func Run(ctx context.Context, graph *model.Graph, options Options) (*Report, error) {
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	calls, err := Calls(graph, options.Answers)
	if err != nil {
		return nil, err
	}
	var expect *expr.Program
	if strings.TrimSpace(options.Expect) != "" {
		if expect, err = expr.CompileCondition(options.Expect); err != nil {
			return nil, fmt.Errorf("expect: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, delivered, err := inputEvents(ctx, graph, options.Input)
	if err != nil {
		return nil, fmt.Errorf("input: %w", err)
	}
	report := &Report{Input: delivered, Events: len(events)}
	fail := func(format string, args ...any) (*Report, error) {
		report.Failure = fmt.Sprintf(format, args...)
		return report, nil
	}

	rec := newRecorder()
	for _, call := range calls {
		s, err := newStandIn(call, rec)
		if err != nil {
			return nil, err
		}
		defer s.close()
		if err := s.redirect(call.node); err != nil {
			return nil, fmt.Errorf("node %q: %w", call.Node, err)
		}
	}

	a, err := app.NewApp(*graph)
	if err != nil {
		return nil, err
	}
	a.Observe(rec.observe)
	defer a.Release()

	in := make(chan any, len(events))
	out := make(chan any, 64)
	if _, err := a.GenerateFlow(ctx, extension.NewChanSource(in), extension.NewReplySink(out)); err != nil {
		return fail("the flow of the graph cannot be built: %v", err)
	}
	for _, event := range events {
		in <- event
	}
	close(in)

	// The flow ends when the input has gone through: out is then closed.
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var results []streams.Event
	for finished := false; !finished; {
		select {
		case e, open := <-out:
			if !open {
				finished = true
				break
			}
			if ev, ok := e.(streams.Event); ok {
				results = append(results, ev)
			}
		case <-deadline.C:
			report.Steps, report.FailedAt = rec.steps()
			report.Results = len(results)
			return fail("the graph did not finish in %s: a node did not answer", timeout)
		}
	}
	report.Steps, report.FailedAt = rec.steps()
	report.Results = len(results)
	for _, result := range results {
		if result.GetStatus() >= 400 {
			report.Errors++
		}
	}

	if len(results) == 0 {
		if node, why := rec.unanswered(); node != "" {
			report.FailedAt = node
			return fail("%s", why)
		}
		return fail("the graph emitted nothing for the input (a node dropped it), so there is no result")
	}

	// Every result is checked; the first that fails is the one shown.
	// An expectation that tests the status is one that expects a failure.
	// Any other is about a result, and an error is not one, even when the
	// expression happens to hold for its body.
	expectsFailure := expect != nil && statusPattern.MatchString(options.Expect)
	shown, failure := results[0], ""
	for i, result := range results {
		why := ""
		holds, err := true, error(nil)
		if expect != nil {
			holds, err = expect.EvalBool(ctx, expr.EventVars(result))
		}
		switch {
		case result.GetStatus() >= 400 && (err != nil || !holds || !expectsFailure):
			why = fmt.Sprintf("the graph failed (status %d): %s", result.GetStatus(), errorText(result))
		case err != nil:
			why = fmt.Sprintf("expect cannot be evaluated on the result: %v", err)
		case !holds:
			why = fmt.Sprintf("expect is false for the result: %s", strings.Join(strings.Fields(options.Expect), " "))
		}
		if why != "" {
			if len(results) > 1 {
				why = fmt.Sprintf("result %d of %d: %s", i+1, len(results), why)
			}
			shown, failure = result, why
			break
		}
	}
	report.Result = describe(shown)
	report.Body = bodyText(shown)
	if len(results) != len(events) {
		report.Notes = append(report.Notes, fmt.Sprintf("the input made %d event(s) and the graph emitted %d result(s): a node dropped, split or gathered events", len(events), len(results)))
	}
	if failure != "" {
		// A node that had no answer says so itself, more plainly than the
		// error it was turned into on the way out.
		if node, why := rec.unanswered(); node != "" && node == report.FailedAt {
			failure = why
		}
		return fail("%s", failure)
	}
	// Nothing failed that was not expected to.
	report.FailedAt = ""
	report.Passed = true
	return report, nil
}

// statusPattern finds the variable status in an expectation.
var statusPattern = regexp.MustCompile(`\bstatus\b`)

// bodyText returns the body of a result when it is text, for a reader to
// compare with what was asked.
func bodyText(ev streams.Event) string {
	if streams.MainPart(ev) != nil {
		return ""
	}
	return textOf(ev.GetBody(), ev.GetContentType())
}

// textOf returns a body as text when it is text: JSON on one line, cut at
// maxBody bytes. Anything else gives the empty string.
func textOf(body []byte, contentType string) string {
	if len(body) == 0 || !utf8.Valid(body) || !(textual(contentType) || sniff(body) == "application/json") {
		return ""
	}
	var compact bytes.Buffer
	if json.Compact(&compact, body) == nil {
		body = compact.Bytes()
	}
	if len(body) > maxBody {
		cut := maxBody
		for cut > 0 && !utf8.RuneStart(body[cut]) {
			cut--
		}
		return string(body[:cut]) + fmt.Sprintf("... (%d bytes in all)", len(body))
	}
	return string(body)
}

// recorder gathers what the observer of the application and the stand-ins
// report during a dry run.
type recorder struct {
	mu       sync.Mutex
	order    []string
	nodes    map[string]*observed
	standIns map[string][]string // node → what its stand-in received and answered
	sent     map[string][]string // node → the bodies of its first requests, when text
	missing  map[string]string   // node → why its stand-in had no answer
	asked    []string            // the nodes of missing, in the order they were called
}

type observed struct {
	node    *model.Node
	label   string
	in, out any
	ins     int
	// errors holds the IDs of the events that entered as errors: the node
	// passes them on, and they are not its own.
	errors   map[string]bool
	failedBy bool
	errText  string
}

func newRecorder() *recorder {
	return &recorder{nodes: map[string]*observed{}, standIns: map[string][]string{}, sent: map[string][]string{}, missing: map[string]string{}}
}

// observe is the app.Observer of a dry run.
func (r *recorder) observe(node *model.Node, label string, leaving bool, event any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.nodes[label]
	if !ok {
		o = &observed{node: node, label: label, errors: map[string]bool{}}
		r.nodes[label] = o
		r.order = append(r.order, label)
	}
	ev, _ := event.(streams.Event)
	if !leaving {
		o.ins++
		if o.in == nil {
			o.in = event
		}
		if ev != nil && streams.IsError(event) {
			o.errors[string(ev.GetID())] = true
		}
		return
	}
	// The first event that left is the one described, unless a later one
	// is an error the node made: that is what the reader looks for. An
	// error is the node's own unless it entered as one. Events keep their
	// ID through a node; the only event a node has seen stands for the
	// case that it does not.
	entered := ev != nil && o.errors[string(ev.GetID())]
	if !entered && o.ins == 1 && o.in != nil && streams.IsError(o.in) {
		entered = true
	}
	madeError := streams.IsError(event) && !entered
	if o.out == nil || (madeError && !o.failedBy) {
		o.out = event
	}
	if madeError && !o.failedBy {
		o.failedBy = true
		if ev != nil {
			o.errText = errorText(ev)
		}
	}
}

// standIn records what the stand-in of a node received and answered.
func (r *recorder) standIn(node, note string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.standIns[node] = append(r.standIns[node], note)
}

// maxSent is how many request bodies of a node a report keeps.
const maxSent = 3

// request records the body of a request a node sent, when it is text.
func (r *recorder) request(node string, body []byte, contentType string) {
	text := textOf(body, contentType)
	if text == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sent[node]) < maxSent {
		r.sent[node] = append(r.sent[node], text)
	}
}

// noAnswer records that the stand-in of a node was called and had no answer
// to give.
func (r *recorder) noAnswer(node, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.missing[node]; !ok {
		r.missing[node] = why
		r.asked = append(r.asked, node)
	}
}

// unanswered returns the first node whose stand-in had no answer, and why.
func (r *recorder) unanswered() (node, why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.asked) == 0 {
		return "", ""
	}
	return r.asked[0], r.missing[r.asked[0]]
}

// steps returns the nodes the input reached, in the order it reached them,
// and the node a failure is to be attributed to: the service node that made
// an error, or, when none did (a switch that matches nothing, a merge that
// fails), the innermost composite node the error came out of.
func (r *recorder) steps() ([]Step, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	steps := make([]Step, 0, len(r.order))
	failedAt, composite := "", -1
	for _, label := range r.order {
		o := r.nodes[label]
		leaf := o.node.Type == model.Service
		kind := string(o.node.Type)
		if leaf {
			kind = o.node.Config.Kind
		}
		step := Step{Node: label, Kind: kind, In: describeShort(o.in), Count: o.ins}
		if o.out == nil {
			step.Out = "nothing: the event was dropped, or the flow ended before the node answered"
		} else {
			step.Out = describeShort(o.out)
		}
		if o.failedBy {
			if leaf {
				step.Error = o.errText
				if failedAt == "" {
					failedAt = label
				}
			} else {
				// The deepest composite is the one reached last.
				composite = len(steps)
			}
		}
		step.StandIn = collapse(r.standIns[label])
		step.Sent = append([]string(nil), r.sent[label]...)
		if step.Count <= 1 {
			step.Count = 0
		}
		steps = append(steps, step)
	}
	if failedAt == "" && composite >= 0 {
		steps[composite].Error = r.nodes[steps[composite].Node].errText
		failedAt = steps[composite].Node
	}
	return steps, failedAt
}

// maxNotes is how many different notes of a stand-in a step keeps.
const maxNotes = 3

// collapse counts the notes that repeat (a node called once per frame says
// the same thing every time) and keeps the first few that differ.
func collapse(notes []string) []string {
	if len(notes) == 0 {
		return nil
	}
	var kept []string
	count := map[string]int{}
	for _, note := range notes {
		if count[note] == 0 {
			kept = append(kept, note)
		}
		count[note]++
	}
	rest := 0
	if len(kept) > maxNotes {
		for _, note := range kept[maxNotes:] {
			rest += count[note]
		}
		kept = kept[:maxNotes]
	}
	for i, note := range kept {
		if count[note] > 1 {
			kept[i] = fmt.Sprintf("%s (%d times)", note, count[note])
		}
	}
	if rest > 0 {
		kept = append(kept, fmt.Sprintf("and %d more calls, with other requests", rest))
	}
	return kept
}

// describeShort describes an element of a flow for a step of the trace: an
// error by its status alone, as its message is said once, at the node that
// made it.
func describeShort(element any) string {
	if ev, ok := element.(streams.Event); ok && ev != nil && ev.GetStatus() >= 400 {
		return fmt.Sprintf("error %d", ev.GetStatus())
	}
	return describeAny(element)
}
