// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
)

// fill sends values into the buffer while nothing reads its output.
func fill(t *testing.T, b *flow.Buffer, values ...any) {
	t.Helper()
	for _, v := range values {
		select {
		case b.In() <- v:
		case <-time.After(time.Second):
			t.Fatalf("buffer did not accept %v", v)
		}
	}
	time.Sleep(20 * time.Millisecond) // let the buffer settle
}

func drain(b *flow.Buffer) []any {
	close(b.In())
	var out []any
	for v := range b.Out() {
		out = append(out, v)
	}
	return out
}

func equal(got []any, want ...any) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestBuffer_DropOldestKeepsTheLatest(t *testing.T) {
	var dropped []any
	var depth atomic.Int32
	b := flow.NewBuffer(2, flow.OverflowDropOldest,
		func(n int) { depth.Store(int32(n)) },
		func(v any) { dropped = append(dropped, v) })

	fill(t, b, 1, 2, 3, 4, 5)
	if depth.Load() != 2 {
		t.Errorf("expected 2 waiting elements, got %d", depth.Load())
	}
	if got := drain(b); !equal(got, 4, 5) {
		t.Errorf("expected the two latest elements, got %v", got)
	}
	if !equal(dropped, 1, 2, 3) {
		t.Errorf("expected the oldest elements to be dropped, got %v", dropped)
	}
}

func TestBuffer_DropNewestKeepsTheFirst(t *testing.T) {
	var dropped []any
	b := flow.NewBuffer(2, flow.OverflowDropNewest, nil, func(v any) { dropped = append(dropped, v) })

	fill(t, b, 1, 2, 3, 4)
	if got := drain(b); !equal(got, 1, 2) {
		t.Errorf("expected the first two elements, got %v", got)
	}
	if !equal(dropped, 3, 4) {
		t.Errorf("expected the arriving elements to be dropped, got %v", dropped)
	}
}

// With the block policy nothing is lost: a full buffer makes the producer wait.
func TestBuffer_BlockPushesBack(t *testing.T) {
	b := flow.NewBuffer(2, flow.OverflowBlock, nil, func(any) { t.Error("the block policy must not drop") })

	fill(t, b, 1, 2)
	select {
	case b.In() <- 3:
		t.Fatal("a full buffer accepted another element")
	case <-time.After(50 * time.Millisecond):
	}
	// Reading one element makes room for one more.
	if v := <-b.Out(); v != 1 {
		t.Fatalf("expected 1, got %v", v)
	}
	fill(t, b, 3)
	if got := drain(b); !equal(got, 2, 3) {
		t.Errorf("expected the remaining elements in order, got %v", got)
	}
}

// A failure must not disappear because the queue was full.
func TestBuffer_ErrorEventsAreNeverDropped(t *testing.T) {
	failure := streams.NewErrorEvent(context.Background(), errors.New("boom"), 502)
	for _, policy := range []flow.OverflowPolicy{flow.OverflowDropOldest, flow.OverflowDropNewest} {
		var dropped []any
		b := flow.NewBuffer(1, policy, nil, func(v any) { dropped = append(dropped, v) })
		fill(t, b, "a", failure, "b", "c")

		got := drain(b)
		found := false
		for _, v := range got {
			if v == any(failure) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: the error event was lost; delivered %v", policy, got)
		}
		for _, v := range dropped {
			if v == any(failure) {
				t.Errorf("%s: the error event was dropped", policy)
			}
		}
	}
}

func TestParseOverflowPolicy(t *testing.T) {
	if p, err := flow.ParseOverflowPolicy(""); err != nil || p != flow.OverflowBlock {
		t.Errorf("the default policy is block, got %q %v", p, err)
	}
	if _, err := flow.ParseOverflowPolicy("drop_random"); err == nil {
		t.Error("an unknown policy must be rejected")
	}
}
