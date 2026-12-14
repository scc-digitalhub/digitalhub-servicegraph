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
