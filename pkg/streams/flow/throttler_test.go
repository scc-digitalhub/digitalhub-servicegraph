// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow_test

import (
	"testing"
	"time"

	ext "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/internal/assert"
)

func TestThrottler_WithBackpressure(t *testing.T) {
	in := make(chan any)
	out := make(chan any)

	// Each read below spans one tick of the quota reset; a wide interval
	// keeps scheduling delays small compared with it.
	interval := 50 * time.Millisecond
	source := ext.NewChanSource(in)
	throttler := flow.NewThrottler(2, interval, 2, flow.Backpressure)
	sink := ext.NewChanSink(out)
	assert.NotEqual(t, throttler.Out(), nil)

	go writeValues(in)

	go func() {
		source.
			Via(throttler).
			To(sink)
	}()

	outputValues := readValues(interval/2, out)
	assert.Equal(t, []any{"a", "b"}, outputValues)

	outputValues = readValues(interval, out)
	assert.Equal(t, []any{"c", "d"}, outputValues)

	outputValues = readValues(interval, out)
	assert.Equal(t, []any{"e", "f"}, outputValues)

	outputValues = readValues(interval, out)
	assert.Equal(t, []any{"g"}, outputValues)

	outputValues = readValues(interval, out)
	var empty []any
	assert.Equal(t, empty, outputValues)
}

func TestThrottler_WithDiscard(t *testing.T) {
	in := make(chan any, 7)
	out := make(chan any, 7)

	interval := 100 * time.Millisecond
	source := ext.NewChanSource(in)
	throttler := flow.NewThrottler(2, interval, 1, flow.Discard)
	sink := ext.NewChanSink(out)

	go writeValues(in)

	go func() {
		source.
			Via(throttler).
			To(sink)
	}()

	// The whole input arrives at once. The throttler passes two elements
	// per interval, holds one more while it waits for the quota and has
	// room for one in its buffer: the rest is discarded. Which elements
	// besides the first get through depends on how its goroutines are
	// scheduled, so only that is checked.
	first := readValues(interval/2, out)
	rest := readValues(3*interval, out) // returns when the output closes
	all := append(append([]any(nil), first...), rest...)

	if len(first) < 1 || len(first) > 2 || first[0] != "a" {
		t.Fatalf("first interval: got %v, want a, then at most one more element", first)
	}
	if len(all) > 4 {
		t.Fatalf("got %v: more elements than the quota and the throttler's buffer allow", all)
	}
	for k := 1; k < len(all); k++ {
		if all[k].(string) <= all[k-1].(string) {
			t.Fatalf("got %v: the elements are not in input order", all)
		}
	}
	select {
	case v, open := <-out:
		if open {
			t.Fatalf("unexpected element %v after the input was exhausted", v)
		}
	case <-time.After(interval):
		t.Fatal("the output was not closed")
	}
}

// In discard mode with room for the whole input nothing is discarded, so the
// quota alone decides: exactly two elements per interval, in order. (The
// test above cannot tell a throttler that lets too few through.)
func TestThrottler_DiscardModeAppliesTheQuota(t *testing.T) {
	in := make(chan any, 7)
	out := make(chan any, 7)

	interval := 50 * time.Millisecond
	source := ext.NewChanSource(in)
	throttler := flow.NewThrottler(2, interval, 7, flow.Discard)
	sink := ext.NewChanSink(out)

	go writeValues(in)

	go func() {
		source.
			Via(throttler).
			To(sink)
	}()

	assert.Equal(t, []any{"a", "b"}, readValues(interval/2, out))
	assert.Equal(t, []any{"c", "d"}, readValues(interval, out))
	assert.Equal(t, []any{"e", "f"}, readValues(interval, out))
	assert.Equal(t, []any{"g"}, readValues(interval, out))
	var empty []any
	assert.Equal(t, empty, readValues(interval, out))
}

func TestThrottler_NonPositiveElements(t *testing.T) {
	assert.Panics(t, func() {
		flow.NewThrottler(0, time.Second, 1, flow.Discard)
	})
	assert.Panics(t, func() {
		flow.NewThrottler(-1, time.Second, 1, flow.Discard)
	})
}

func TestThrottler_NonPositiveBufferSize(t *testing.T) {
	assert.Panics(t, func() {
		flow.NewThrottler(1, time.Second, 0, flow.Backpressure)
	})
	assert.Panics(t, func() {
		flow.NewThrottler(1, time.Second, -1, flow.Backpressure)
	})
}

func TestThrottler_UnsupportedThrottleMode(t *testing.T) {
	assert.Panics(t, func() {
		flow.NewThrottler(2, time.Second, 1, flow.ThrottleMode(3))
	})
}

func writeValues(in chan any) {
	inputValues := []string{"a", "b", "c", "d", "e", "f", "g"}
	ingestSlice(inputValues, in)
	close(in)
}

func readValues(timeout time.Duration, out <-chan any) []any {
	var outputValues []any
	timer := time.NewTimer(timeout)
	for {
		select {
		case e := <-out:
			if e != nil {
				outputValues = append(outputValues, e)
			} else {
				timer.Stop()
				return outputValues
			}
		case <-timer.C:
			return outputValues
		}
	}
}
