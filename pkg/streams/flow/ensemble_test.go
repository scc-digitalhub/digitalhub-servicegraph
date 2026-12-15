// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
)

func textEvent(body string) streams.Event {
	ev, _ := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "text/plain"}, nil, 200)
	return ev
}

// branch builds an ensemble branch that derives its output from its input.
func branch(parallelism int, fn func(in streams.Event) (body string, status int, drop bool)) streams.Flow {
	return flow.NewFlatMap(func(e any) []any {
		in := e.(streams.Event)
		body, status, drop := fn(in)
		if drop {
			return nil
		}
		if status >= 400 {
			return []any{streams.NewErrorEventFrom(in, errors.New(body), status)}
		}
		out, _ := streams.Derive(in).WithBody([]byte(body)).WithHeaders(map[string]string{"Content-Type": "text/plain"}).Build()
		return []any{out}
	}, parallelism)
}

func tag(prefix string) func(streams.Event) (string, int, bool) {
	return func(in streams.Event) (string, int, bool) { return prefix + string(in.GetBody()) + ";", 200, false }
}

// runEnsemble feeds inputs through an ensemble with the given branches and
// returns everything it emits.
func runEnsemble(t *testing.T, spec map[string]any, inputs []any, branches ...streams.Flow) []any {
	t.Helper()
	parsed, err := flow.ParseEnsembleSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	ens := flow.NewEnsemble(extension.NewChanSource(in), len(branches), parsed.MergeFunction(), parsed, nil)
	outs := make([]streams.Flow, len(branches))
	for i, b := range branches {
		outs[i] = ens.Branch(i).Via(b)
	}
	joined := ens.Join(outs...)
	go func() {
		for _, v := range inputs {
			in <- v
		}
		close(in)
	}()
	var results []any
	timeout := time.After(10 * time.Second)
	for {
		select {
		case v, ok := <-joined.Out():
			if !ok {
				return results
			}
			results = append(results, v)
		case <-timeout:
			t.Fatalf("ensemble did not complete; got %d results", len(results))
		}
	}
}

func concat() map[string]any { return map[string]any{"merge_mode": "concat"} }

// The scenario that used to mix events: one branch has several workers and
// answers in a different order than the other.
func TestEnsemble_JoinsByEventIDWhenBranchesReorder(t *testing.T) {
	const n = 200
	inputs := make([]any, n)
	ids := map[string]streams.ID{}
	for i := range inputs {
		ev := textEvent(fmt.Sprint(i))
		inputs[i] = ev
		ids[fmt.Sprint(i)] = ev.GetID()
	}
	slow := branch(8, func(in streams.Event) (string, int, bool) {
		time.Sleep(time.Duration(rand.Intn(3)) * time.Millisecond)
		return "a" + string(in.GetBody()) + ";", 200, false
	})
	results := runEnsemble(t, concat(), inputs, slow, branch(1, tag("b")))

	if len(results) != n {
		t.Fatalf("expected %d results, got %d", n, len(results))
	}
	for _, r := range results {
		ev := r.(streams.Event)
		parts := strings.Split(strings.TrimSuffix(string(ev.GetBody()), ";"), ";")
		if len(parts) != 2 || parts[0][1:] != parts[1][1:] || parts[0][0] != 'a' || parts[1][0] != 'b' {
			t.Fatalf("branch results of different events were merged: %q", ev.GetBody())
		}
		if ev.GetID() != ids[parts[0][1:]] {
			t.Fatalf("merged event must carry the ID of its source event")
		}
	}
}

func TestEnsemble_FailFastReturnsTheBranchError(t *testing.T) {
	input := textEvent("x")
	failing := branch(1, func(streams.Event) (string, int, bool) { return "model exploded", 503, false })
	results := runEnsemble(t, concat(), []any{input}, branch(1, tag("a")), failing)

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	ev := results[0].(streams.Event)
	if ev.GetStatus() != 503 || !strings.Contains(string(ev.GetBody()), "model exploded") || ev.GetID() != input.GetID() {
		t.Errorf("expected the branch error for the same event, got status=%d body=%s", ev.GetStatus(), ev.GetBody())
	}
}

func TestEnsemble_PartialMergesTheSuccessfulBranches(t *testing.T) {
	spec := map[string]any{"merge_mode": "concat", "on_error": "partial"}
	// A branch is a running stream: each ensemble needs its own instance.
	failing := func() streams.Flow {
		return branch(1, func(streams.Event) (string, int, bool) { return "down", 500, false })
	}

	results := runEnsemble(t, spec, []any{textEvent("x")}, branch(1, tag("a")), failing(), branch(1, tag("c")))
	ev := results[0].(streams.Event)
	if ev.GetStatus() != 200 || string(ev.GetBody()) != "ax;cx;" {
		t.Errorf("expected the two successful branches merged, got status=%d body=%q", ev.GetStatus(), ev.GetBody())
	}
	if ev.GetHeader(flow.FailedBranchesHeader) != "1" {
		t.Errorf("expected the failed branch to be reported, got %q", ev.GetHeader(flow.FailedBranchesHeader))
	}

	// When no branch succeeds the ensemble fails even with the partial policy.
	results = runEnsemble(t, spec, []any{textEvent("x")}, failing(), branch(1, func(streams.Event) (string, int, bool) { return "also down", 502, false }))
	if ev := results[0].(streams.Event); ev.GetStatus() != 500 {
		t.Errorf("expected the first branch error when all branches fail, got %d", ev.GetStatus())
	}
}

func TestEnsemble_PartialKeepsBranchPositionsInTemplates(t *testing.T) {
	spec := map[string]any{"merge_mode": "concat_template", "on_error": "partial",
		"template": `{{ (index . 0).v }}|{{ (index . 1).v }}|{{ (index . 2).v }}`}
	json := func(v string) func(streams.Event) (string, int, bool) {
		return func(streams.Event) (string, int, bool) { return `{"v":"` + v + `"}`, 200, false }
	}
	failing := branch(1, func(streams.Event) (string, int, bool) { return "down", 500, false })
	results := runEnsemble(t, spec, []any{textEvent("x")}, branch(1, json("first")), failing, branch(1, json("third")))
	if got := string(results[0].(streams.Event).GetBody()); got != "first|<no value>|third" {
		t.Errorf("unexpected template output: %q", got)
	}
}

// A branch that loses an event must not block the ensemble for ever.
func TestEnsemble_JoinTimeoutResolvesMissingBranch(t *testing.T) {
	dropSecond := branch(1, func(in streams.Event) (string, int, bool) {
		return "b" + string(in.GetBody()) + ";", 200, string(in.GetBody()) == "2"
	})
	in := make(chan any)
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 100})
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, []string{"left", "right"})
	joined := ens.Join(ens.Branch(0).Via(branch(1, tag("a"))), ens.Branch(1).Via(dropSecond))

	events := []streams.Event{textEvent("1"), textEvent("2"), textEvent("3")}
	go func() {
		for _, ev := range events {
			in <- ev
		}
	}() // the input stays open: only the timeout can resolve event 2

	byID := map[streams.ID]streams.Event{}
	for len(byID) < 3 {
		select {
		case v := <-joined.Out():
			byID[v.(streams.Event).GetID()] = v.(streams.Event)
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out; got %d of 3 results", len(byID))
		}
	}
	close(in)
	if got := string(byID[events[0].GetID()].GetBody()); got != "a1;b1;" {
		t.Errorf("event 1: %q", got)
	}
	if got := string(byID[events[2].GetID()].GetBody()); got != "a3;b3;" {
		t.Errorf("event 3 must not be paired with event 2's missing result: %q", got)
	}
	missing := byID[events[1].GetID()]
	if missing.GetStatus() != 504 || !strings.Contains(string(missing.GetBody()), "no result from branch right") {
		t.Errorf("event 2: expected a 504 naming the silent branch, got %d %s", missing.GetStatus(), missing.GetBody())
	}
}

func TestEnsemble_PendingLimitResolvesOldest(t *testing.T) {
	// One branch loses every event. Without a limit all 40 events would wait
	// until the stream ends; with it the oldest are resolved as the stream
	// goes. (The limit must exceed the handful of events in flight inside a
	// healthy branch, which have not delivered their result yet.)
	dropAll := branch(1, func(streams.Event) (string, int, bool) { return "", 200, true })
	spec := map[string]any{"merge_mode": "concat", "on_error": "partial", "max_pending": 8}
	inputs := make([]any, 40)
	for i := range inputs {
		inputs[i] = textEvent(fmt.Sprint(i + 1))
	}
	results := runEnsemble(t, spec, inputs, branch(1, tag("a")), dropAll)

	if len(results) != len(inputs) {
		t.Fatalf("every event must be resolved, got %d results", len(results))
	}
	for i, r := range results {
		ev := r.(streams.Event)
		if want := fmt.Sprintf("a%d;", i+1); string(ev.GetBody()) != want || ev.GetHeader(flow.FailedBranchesHeader) != "1" {
			t.Errorf("result %d: got %q (failed branches %q), want %q", i, ev.GetBody(), ev.GetHeader(flow.FailedBranchesHeader), want)
		}
	}
}

// A result that arrives after its event was resolved by the join timeout must
// be discarded, not attached to another event.
func TestEnsemble_LateResultIsNotAttachedToAnotherEvent(t *testing.T) {
	slowFirst := branch(4, func(in streams.Event) (string, int, bool) {
		if string(in.GetBody()) == "1" {
			time.Sleep(400 * time.Millisecond) // well past the join timeout
		}
		return "b" + string(in.GetBody()) + ";", 200, false
	})
	in := make(chan any)
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 100})
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, nil)
	joined := ens.Join(ens.Branch(0).Via(branch(1, tag("a"))), ens.Branch(1).Via(slowFirst))

	first := textEvent("1")
	go func() {
		in <- first
		// Later events are waiting when the late result of event 1 arrives;
		// one of them never gets its own second result in time either.
		time.Sleep(300 * time.Millisecond)
		in <- textEvent("2")
		in <- textEvent("3")
		time.Sleep(300 * time.Millisecond)
		close(in)
	}()

	var bodies []string
	for v := range joined.Out() {
		ev := v.(streams.Event)
		if ev.GetID() == first.GetID() {
			if ev.GetStatus() != 504 {
				t.Errorf("event 1 should have timed out, got %d %s", ev.GetStatus(), ev.GetBody())
			}
			continue
		}
		bodies = append(bodies, string(ev.GetBody()))
	}
	for _, body := range bodies {
		if body != "a2;b2;" && body != "a3;b3;" {
			t.Errorf("a late result was attached to another event: %q", body)
		}
	}
	if len(bodies) != 2 {
		t.Errorf("expected results for events 2 and 3, got %v", bodies)
	}
}

// Elements without an ID (plain values, or events a branch did not derive)
// are matched in arrival order, as before.
func TestEnsemble_FallsBackToArrivalOrder(t *testing.T) {
	upper := flow.NewMap(func(s string) string { return strings.ToUpper(s) }, 1)
	same := flow.NewMap(func(s string) string { return s }, 1)
	results := runEnsemble(t, concat(), []any{"a", "b", "c"}, upper, same)
	if len(results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(results))
	}
	for i, want := range []string{"Aa", "Bb", "Cc"} {
		if got := string(results[i].(streams.Event).GetBody()); got != want {
			t.Errorf("result %d: got %q, want %q", i, got, want)
		}
	}
}

func TestParseEnsembleSpec(t *testing.T) {
	spec, err := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat"})
	if err != nil || spec.OnError != flow.FailFast || spec.MaxPending != flow.DefaultMaxPending || spec.JoinTimeoutMs != 0 {
		t.Fatalf("defaults not applied: %+v err=%v", spec, err)
	}
	for name, bad := range map[string]map[string]any{
		"missing merge mode": {},
		"unknown merge mode": {"merge_mode": "zip"},
		"missing template":   {"merge_mode": "concat_template"},
		"broken template":    {"merge_mode": "concat_template", "template": "{{ .x "},
		"unknown policy":     {"merge_mode": "concat", "on_error": "ignore"},
		"negative timeout":   {"merge_mode": "concat", "join_timeout_ms": -1},
		"negative limit":     {"merge_mode": "concat", "max_pending": -1},
		"misspelled key":     {"merge_mode": "concat", "on-error": "partial"},
	} {
		if _, err := flow.ParseEnsembleSpec(bad); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

// manualBranch is a branch whose results the test emits by hand: every input
// is recorded, and nothing comes out until the test sends it.
type manualBranch struct {
	in, out *flow.PassThrough
	inputs  chan streams.Event
}

func newManualBranch() *manualBranch {
	b := &manualBranch{in: flow.NewPassThrough(), out: flow.NewPassThrough(), inputs: make(chan streams.Event, 4096)}
	go func() {
		for v := range b.in.Out() {
			b.inputs <- v.(streams.Event)
		}
	}()
	return b
}

func (b *manualBranch) emit(v any) { b.out.In() <- v }

// attach feeds the ensemble branch into the manual branch and returns the
// manual branch's output, to be passed to Join.
func (b *manualBranch) attach(branchInput streams.Flow) streams.Flow {
	branchInput.Via(b.in)
	return b.out
}

func expectResult(t *testing.T, out streams.Flow, timeout time.Duration) streams.Event {
	t.Helper()
	select {
	case v := <-out.Out():
		return v.(streams.Event)
	case <-time.After(timeout):
		t.Fatal("no result from the ensemble")
		return nil
	}
}

// A result whose event was resolved so long ago that the ensemble no longer
// remembers it must be discarded, not attached to whichever event is
// waiting.
func TestEnsemble_ForgottenLateResultIsDiscarded(t *testing.T) {
	in := make(chan any)
	// A small max_pending gives the smallest memory of resolved events (1024).
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 50, "max_pending": 10})
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, []string{"a", "b"})
	manual := newManualBranch()
	joined := ens.Join(ens.Branch(0).Via(branch(1, tag("a"))), manual.attach(ens.Branch(1)))

	late := textEvent("late")
	in <- late
	<-manual.inputs // branch b holds on to it
	if r := expectResult(t, joined, 2*time.Second); r.GetID() != late.GetID() || r.GetStatus() != 504 {
		t.Fatalf("expected the join timeout for the first event, got %d %s", r.GetStatus(), r.GetBody())
	}

	// Many events later the ensemble has forgotten the first one.
	for i := 0; i < 1100; i++ {
		ev := textEvent(fmt.Sprint(i))
		in <- ev
		manual.emit(mustDerive(<-manual.inputs, "b"+fmt.Sprint(i)+";"))
		expectResult(t, joined, 2*time.Second)
	}

	waiting := textEvent("next")
	in <- waiting
	<-manual.inputs
	manual.emit(mustDerive(late, "bLATE;")) // the result of the very first event
	r := expectResult(t, joined, 2*time.Second)
	if r.GetID() != waiting.GetID() || strings.Contains(string(r.GetBody()), "LATE") {
		t.Fatalf("the forgotten late result was merged into another event: %s", r.GetBody())
	}
	close(in)
}

func mustDerive(parent streams.Event, body string) streams.Event {
	ev, _ := streams.Derive(parent).WithBody([]byte(body)).WithHeaders(map[string]string{"Content-Type": "text/plain"}).Build()
	return ev
}

// A branch matched by arrival order (its results carry no event ID, like
// those of a WebSocket node) must stay aligned after a join timeout: the late
// result of the timed-out event used to be paired with the next event, and
// every later pairing was shifted by one.
func TestEnsemble_ArrivalOrderBranchStaysAlignedAfterTimeout(t *testing.T) {
	in := make(chan any)
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 50})
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, []string{"a", "b"})
	manual := newManualBranch()
	joined := ens.Join(ens.Branch(0).Via(branch(1, tag("a"))), manual.attach(ens.Branch(1)))

	anonymous := func(body string) streams.Event { // a result that is not derived from its input
		ev, _ := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "text/plain"}, nil, 200)
		return ev
	}

	first := textEvent("1")
	in <- first
	<-manual.inputs
	if r := expectResult(t, joined, 2*time.Second); r.GetID() != first.GetID() || r.GetStatus() != 504 {
		t.Fatalf("expected the join timeout for event 1, got %d %s", r.GetStatus(), r.GetBody())
	}
	manual.emit(anonymous("b1;")) // event 1's result, too late

	for _, n := range []string{"2", "3"} {
		ev := textEvent(n)
		in <- ev
		<-manual.inputs
		manual.emit(anonymous("b" + n + ";"))
		r := expectResult(t, joined, 2*time.Second)
		if want := "a" + n + ";b" + n + ";"; r.GetID() != ev.GetID() || string(r.GetBody()) != want {
			t.Fatalf("event %s: got %q, want %q", n, r.GetBody(), want)
		}
	}
	close(in)
}

// With fail_fast, a failed branch fails the event at once; it used to wait
// for the slowest branch (and, with no join timeout, for ever).
func TestEnsemble_FailFastDoesNotWaitForOtherBranches(t *testing.T) {
	in := make(chan any)
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat"}) // no join timeout
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, []string{"a", "b"})
	manual := newManualBranch()
	failing := branch(1, func(streams.Event) (string, int, bool) { return "unavailable", 503, false })
	joined := ens.Join(ens.Branch(0).Via(failing), manual.attach(ens.Branch(1)))

	ev := textEvent("x")
	in <- ev
	<-manual.inputs // branch b never answers
	r := expectResult(t, joined, time.Second)
	if r.GetID() != ev.GetID() || r.GetStatus() != 503 {
		t.Fatalf("expected the branch error at once, got %d %s", r.GetStatus(), r.GetBody())
	}

	// b's answer, when it comes, is discarded as late.
	manual.emit(mustDerive(ev, "b;"))
	next := textEvent("y")
	in <- next
	<-manual.inputs
	manual.emit(mustDerive(next, "by;"))
	if r := expectResult(t, joined, time.Second); r.GetID() != next.GetID() || r.GetStatus() != 503 {
		t.Fatalf("unexpected result for the next event: %d %s", r.GetStatus(), r.GetBody())
	}
	close(in)
}

// An error event passed through an arrival-order branch keeps its ID; that
// must not make the ensemble discard the branch's later results.
func TestEnsemble_PassedThroughErrorKeepsArrivalOrderMatching(t *testing.T) {
	in := make(chan any)
	spec, _ := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "on_error": "partial"})
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, spec.MergeFunction(), spec, []string{"a", "b"})
	manual := newManualBranch()
	joined := ens.Join(ens.Branch(0).Via(branch(1, tag("a"))), manual.attach(ens.Branch(1)))

	failed := streams.NewErrorEventFrom(textEvent("x"), errors.New("upstream failure"), 502)
	in <- failed
	manual.emit(<-manual.inputs) // passed through unchanged, as nodes do with errors
	expectResult(t, joined, time.Second)

	ev := textEvent("2")
	in <- ev
	<-manual.inputs
	fresh, _ := streams.NewGenericEvent(context.Background(), []byte("b2;"), "", "", map[string]string{"Content-Type": "text/plain"}, nil, 200)
	manual.emit(fresh)
	if r := expectResult(t, joined, time.Second); string(r.GetBody()) != "a2;b2;" {
		t.Fatalf("the arrival-order result was not merged: %q", r.GetBody())
	}
	close(in)
}

// anonymous is a result that is not derived from its input (like a reply
// received by a WebSocket node): it can only be matched by arrival order.
func anonymous(body string) streams.Event {
	ev, _ := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "text/plain"}, nil, 200)
	return ev
}

// newManualEnsemble builds an ensemble of two manual branches: a (matched by
// ID, its results derived by the test) and b (matched by arrival order).
func newManualEnsemble(t *testing.T, spec map[string]any) (in chan any, a, b *manualBranch, joined streams.Flow) {
	t.Helper()
	parsed, err := flow.ParseEnsembleSpec(spec)
	if err != nil {
		t.Fatal(err)
	}
	in = make(chan any)
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, parsed.MergeFunction(), parsed, []string{"a", "b"})
	a, b = newManualBranch(), newManualBranch()
	joined = ens.Join(a.attach(ens.Branch(0)), b.attach(ens.Branch(1)))
	return in, a, b, joined
}

// fail_fast resolves events out of order. The arrival-order branch's next
// reply still belongs to the oldest event it has not answered; it used to be
// discarded (as the reply owed to the failed event), and the failed event's
// reply was then merged into the other one.
func TestEnsemble_FailFastOutOfOrderKeepsArrivalOrderAligned(t *testing.T) {
	in, a, b, joined := newManualEnsemble(t, map[string]any{"merge_mode": "concat"})
	e1, e2 := textEvent("1"), textEvent("2")
	in <- e1
	in <- e2
	a1, a2 := <-a.inputs, <-a.inputs
	<-b.inputs
	<-b.inputs

	a.emit(streams.NewErrorEventFrom(a2, errors.New("unavailable"), 503)) // event 2 fails first
	if r := expectResult(t, joined, time.Second); r.GetID() != e2.GetID() || r.GetStatus() != 503 {
		t.Fatalf("expected event 2 to fail, got %d %s", r.GetStatus(), r.GetBody())
	}
	b.emit(anonymous("b1;")) // b answers event 1, then event 2
	a.emit(mustDerive(a1, "a1;"))
	if r := expectResult(t, joined, time.Second); r.GetID() != e1.GetID() || string(r.GetBody()) != "a1;b1;" {
		t.Fatalf("event 1: got %q, want %q", r.GetBody(), "a1;b1;")
	}
	b.emit(anonymous("b2;")) // the reply for the failed event: discarded

	e3 := textEvent("3")
	in <- e3
	a.emit(mustDerive(<-a.inputs, "a3;"))
	<-b.inputs
	b.emit(anonymous("b3;"))
	if r := expectResult(t, joined, time.Second); r.GetID() != e3.GetID() || string(r.GetBody()) != "a3;b3;" {
		t.Fatalf("event 3: got %q, want %q", r.GetBody(), "a3;b3;")
	}
	close(in)
}

// The WebSocket node passes an upstream error on at once, ahead of the
// replies it still owes for earlier events. The error fills its own event's
// slot only; it used to move the branch past the earlier events, so their
// replies were joined with later ones (34 of 40 events wrong).
func TestEnsemble_UpstreamErrorDoesNotShiftArrivalOrder(t *testing.T) {
	in, a, b, joined := newManualEnsemble(t, map[string]any{"merge_mode": "concat", "join_timeout_ms": 2000})

	var events []streams.Event
	for n := 1; n <= 4; n++ {
		ev := textEvent(fmt.Sprint(n))
		events = append(events, ev)
		in <- ev
		a.emit(mustDerive(<-a.inputs, fmt.Sprint("a", n, ";")))
		<-b.inputs // b's replies are still owed
	}
	failed := streams.NewErrorEventFrom(textEvent("5"), errors.New("upstream failure"), 502)
	in <- failed
	a.emit(<-a.inputs)
	b.emit(<-b.inputs) // passed on ahead of the owed replies
	if r := expectResult(t, joined, time.Second); r.GetStatus() != 502 {
		t.Fatalf("expected the upstream error first, got %d %s", r.GetStatus(), r.GetBody())
	}
	for n := 1; n <= 4; n++ {
		b.emit(anonymous(fmt.Sprint("b", n, ";")))
		want := fmt.Sprint("a", n, ";b", n, ";")
		if r := expectResult(t, joined, time.Second); r.GetID() != events[n-1].GetID() || string(r.GetBody()) != want {
			t.Fatalf("event %d: got %q, want %q", n, r.GetBody(), want)
		}
	}
	ev := textEvent("6")
	in <- ev
	a.emit(mustDerive(<-a.inputs, "a6;"))
	<-b.inputs
	b.emit(anonymous("b6;"))
	if r := expectResult(t, joined, time.Second); r.GetID() != ev.GetID() || string(r.GetBody()) != "a6;b6;" {
		t.Fatalf("event 6: got %q, want %q", r.GetBody(), "a6;b6;")
	}
	close(in)
}

// A reply later than twice the join timeout is discarded as late, however
// late it is. It used to be presumed lost, and joined with the next event.
func TestEnsemble_SlowReplyIsNotJoinedWithAnotherEvent(t *testing.T) {
	in, a, b, joined := newManualEnsemble(t, map[string]any{"merge_mode": "concat", "join_timeout_ms": 50})

	start := time.Now()
	e1 := textEvent("1")
	in <- e1
	a.emit(mustDerive(<-a.inputs, "a1;"))
	<-b.inputs
	if r := expectResult(t, joined, 2*time.Second); r.GetID() != e1.GetID() || r.GetStatus() != 504 {
		t.Fatalf("expected the join timeout for event 1, got %d %s", r.GetStatus(), r.GetBody())
	}
	time.Sleep(time.Until(start.Add(150 * time.Millisecond))) // three join timeouts

	e2 := textEvent("2")
	in <- e2
	a.emit(mustDerive(<-a.inputs, "a2;"))
	<-b.inputs
	b.emit(anonymous("b1;")) // event 1's reply, very late
	b.emit(anonymous("b2;"))
	if r := expectResult(t, joined, 2*time.Second); r.GetID() != e2.GetID() || string(r.GetBody()) != "a2;b2;" {
		t.Fatalf("event 2: got %d %q, want %q", r.GetStatus(), r.GetBody(), "a2;b2;")
	}
	close(in)
}

// Nothing is guessed: after a reply that never comes, every later reply of
// the branch belongs to the event before its own. With events spaced out,
// that slot is already resolved, so the replies are discarded and the events
// fail - they are never joined with the wrong reply. Every event resolved
// without the branch's reply is reported.
func TestEnsemble_LostReplyFailsLaterEventsRatherThanGuessing(t *testing.T) {
	parsed, err := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 50})
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, parsed.MergeFunction(), parsed, []string{"a", "b"})
	var unanswered []string
	ens.OnUnanswered(func(branch string) { unanswered = append(unanswered, branch) })
	a, b := newManualBranch(), newManualBranch()
	joined := ens.Join(a.attach(ens.Branch(0)), b.attach(ens.Branch(1)))

	e0 := textEvent("0") // answered: b is now known to be matched by arrival order
	in <- e0
	a.emit(mustDerive(<-a.inputs, "a0;"))
	<-b.inputs
	b.emit(anonymous("b0;"))
	if r := expectResult(t, joined, time.Second); string(r.GetBody()) != "a0;b0;" {
		t.Fatalf("event 0: got %q", r.GetBody())
	}

	e1 := textEvent("1") // b's reply is lost
	in <- e1
	a.emit(mustDerive(<-a.inputs, "a1;"))
	<-b.inputs
	if r := expectResult(t, joined, 2*time.Second); r.GetID() != e1.GetID() || r.GetStatus() != 504 {
		t.Fatalf("event 1: expected the join timeout, got %d %s", r.GetStatus(), r.GetBody())
	}
	for n := 2; n <= 4; n++ {
		ev := textEvent(fmt.Sprint(n))
		in <- ev
		a.emit(mustDerive(<-a.inputs, fmt.Sprint("a", n, ";")))
		<-b.inputs
		b.emit(anonymous(fmt.Sprint("b", n, ";")))
		r := expectResult(t, joined, 2*time.Second)
		if r.GetID() != ev.GetID() || r.GetStatus() != 504 {
			t.Fatalf("event %d: expected a failure, got %d %q", n, r.GetStatus(), r.GetBody())
		}
	}
	close(in)
	close(a.out.In()) // the branches end, so the ensemble finishes
	close(b.out.In())
	for range joined.Out() {
	}
	if len(unanswered) != 4 || unanswered[0] != "b" {
		t.Errorf("unanswered reports: got %v, want b for events 1 to 4", unanswered)
	}
}

// An upstream error passes through both branches. When the branch matched by
// ID delivers it first, fail_fast resolves the event; the arrival-order
// branch's copy, arriving afterwards, must still move that branch past the
// event. It used to leave it expecting one more reply, so the next real reply
// was discarded.
func TestEnsemble_LatePassedThroughErrorKeepsArrivalOrderAligned(t *testing.T) {
	in, a, b, joined := newManualEnsemble(t, map[string]any{"merge_mode": "concat", "join_timeout_ms": 1000})

	failed := streams.NewErrorEventFrom(textEvent("x"), errors.New("upstream failure"), 502)
	in <- failed
	a.emit(<-a.inputs) // passed through by a first
	if r := expectResult(t, joined, time.Second); r.GetStatus() != 502 {
		t.Fatalf("expected the upstream error, got %d", r.GetStatus())
	}
	b.emit(<-b.inputs) // and by b afterwards

	ev := textEvent("2")
	in <- ev
	a.emit(mustDerive(<-a.inputs, "a2;"))
	<-b.inputs
	b.emit(anonymous("b2;"))
	if r := expectResult(t, joined, time.Second); r.GetID() != ev.GetID() || string(r.GetBody()) != "a2;b2;" {
		t.Fatalf("got %d %q, want %q", r.GetStatus(), r.GetBody(), "a2;b2;")
	}
	close(in)
}

// A branch known to be matched by arrival order (it contains a WebSocket
// node) is reported for every event it leaves unanswered, even if it has
// never answered at all; it used to be reported only after its first result.
func TestEnsemble_MarkedBranchThatNeverAnswersIsReported(t *testing.T) {
	parsed, err := flow.ParseEnsembleSpec(map[string]any{"merge_mode": "concat", "join_timeout_ms": 30})
	if err != nil {
		t.Fatal(err)
	}
	in := make(chan any)
	ens := flow.NewEnsemble(extension.NewChanSource(in), 2, parsed.MergeFunction(), parsed, []string{"a", "b"})
	var mu sync.Mutex
	var unanswered []string
	ens.OnUnanswered(func(branch string) { mu.Lock(); unanswered = append(unanswered, branch); mu.Unlock() })
	ens.MarkArrivalOrder(1)
	a, b := newManualBranch(), newManualBranch()
	joined := ens.Join(a.attach(ens.Branch(0)), b.attach(ens.Branch(1)))

	for n := 0; n < 10; n++ {
		in <- textEvent(fmt.Sprint(n))
		a.emit(mustDerive(<-a.inputs, "a;"))
		<-b.inputs // b never answers
		if r := expectResult(t, joined, 2*time.Second); r.GetStatus() != 504 {
			t.Fatalf("event %d: expected the join timeout, got %d", n, r.GetStatus())
		}
	}
	close(in)
	close(a.out.In())
	close(b.out.In())
	for range joined.Out() {
	}
	mu.Lock()
	defer mu.Unlock()
	if len(unanswered) != 10 {
		t.Errorf("unanswered reports: got %d, want 10", len(unanswered))
	}
}

// A slot filled by a result carrying its event's ID stays filled after the
// event has dropped out of the ensemble's memory: a branch lagging further
// behind than that window used to count it as still owing a reply, and was
// one event off from then on.
func TestEnsemble_FilledSlotIsRememberedBeyondTheWindow(t *testing.T) {
	// max_pending 10 gives the smallest window (1024 events).
	in, a, b, joined := newManualEnsemble(t, map[string]any{"merge_mode": "concat", "max_pending": 10})
	results := make(chan streams.Event, 4096)
	go func() {
		for v := range joined.Out() {
			results <- v.(streams.Event)
		}
		close(results)
	}()

	const lag = 1100
	for n := 0; n < lag; n++ {
		if n == 49 {
			in <- streams.NewErrorEventFrom(textEvent("x"), errors.New("upstream failure"), 502)
			a.emit(<-a.inputs)
			b.emit(<-b.inputs) // passed on at once, ahead of every reply b owes
			continue
		}
		in <- textEvent(fmt.Sprint(n))
		a.emit(mustDerive(<-a.inputs, fmt.Sprint("a", n, ";")))
		<-b.inputs // b's replies come much later
	}
	// Most of these are for events already resolved (and forgotten); the
	// last ones are for the events still waiting.
	for n := 0; n < lag; n++ {
		if n != 49 {
			b.emit(anonymous(fmt.Sprint("b", n, ";")))
		}
	}

	ev := textEvent("next")
	in <- ev
	a.emit(mustDerive(<-a.inputs, "anext;"))
	<-b.inputs
	b.emit(anonymous("bnext;"))
	close(in)
	close(a.out.In())
	close(b.out.In())
	for r := range results {
		if r.GetID() == ev.GetID() {
			if string(r.GetBody()) != "anext;bnext;" {
				t.Fatalf("the next event got %d %q, want %q", r.GetStatus(), r.GetBody(), "anext;bnext;")
			}
			return
		}
		var an, bn int
		if k, _ := fmt.Sscanf(string(r.GetBody()), "a%d;b%d;", &an, &bn); k == 2 && an != bn {
			t.Fatalf("a reply was joined with the wrong event: %q", r.GetBody())
		}
	}
	t.Fatal("no result for the next event")
}
