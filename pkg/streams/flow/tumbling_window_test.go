// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow_test

import (
	"fmt"
	"testing"
	"time"

	ext "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/internal/assert"
)

// Timing of the tumbling window tests. Seven elements are sent one spacing
// apart and must fall into windows as [a b c] [d e f] [g], so the window
// boundaries have to land between c and d and between f and g:
//
//	elements   150  300  450 | 600  750  900 | 1050        (ms)
//	boundaries                510             1020
//
// Elements can only arrive late (a sleep never returns early, and the window
// starts ticking before the first element is sent), so what matters is the
// room before each boundary: 60 ms and 120 ms. The original values (window
// 50 ms, spacing 15 ms) left 5 ms and 10 ms, which a loaded machine exceeds.
const (
	tumblingTestWindow  = 510 * time.Millisecond
	tumblingTestSpacing = 150 * time.Millisecond
	// The stream is closed after the last boundary has passed.
	tumblingTestClose = 600 * time.Millisecond
)

func TestTumblingWindow(t *testing.T) {
	in := make(chan any)
	out := make(chan any)

	source := ext.NewChanSource(in)
	tumblingWindow := flow.NewTumblingWindow[string](tumblingTestWindow)
	sink := ext.NewChanSink(out)
	assert.NotEqual(t, tumblingWindow.Out(), nil)

	go func() {
		inputValues := []string{"a", "b", "c", "d", "e", "f", "g"}
		for _, v := range inputValues {
			ingestDeferred(v, in, tumblingTestSpacing)
		}
		closeDeferred(in, tumblingTestClose)
	}()

	go func() {
		source.
			Via(tumblingWindow).
			To(sink)
	}()

	outputValues := readSlice[[]string](sink.Out)
	fmt.Println(outputValues)

	assert.Equal(t, 3, len(outputValues)) // [[a b c] [d e f] [g]]

	assert.Equal(t, []string{"a", "b", "c"}, outputValues[0])
	assert.Equal(t, []string{"d", "e", "f"}, outputValues[1])
	assert.Equal(t, []string{"g"}, outputValues[2])
}

func TestTumblingWindow_Ptr(t *testing.T) {
	in := make(chan any)
	out := make(chan any)

	source := ext.NewChanSource(in)
	tumblingWindow := flow.NewTumblingWindow[*string](tumblingTestWindow)
	sink := ext.NewChanSink(out)
	assert.NotEqual(t, tumblingWindow.Out(), nil)

	go func() {
		inputValues := ptrSlice([]string{"a", "b", "c", "d", "e", "f", "g"})
		for _, v := range inputValues {
			ingestDeferred(v, in, tumblingTestSpacing)
		}
		closeDeferred(in, tumblingTestClose)
	}()

	go func() {
		source.
			Via(tumblingWindow).
			To(sink)
	}()

	outputValues := readSlice[[]*string](sink.Out)
	fmt.Println(outputValues)

	assert.Equal(t, 3, len(outputValues)) // [[a b c] [d e f] [g]]

	assert.Equal(t, ptrSlice([]string{"a", "b", "c"}), outputValues[0])
	assert.Equal(t, ptrSlice([]string{"d", "e", "f"}), outputValues[1])
	assert.Equal(t, ptrSlice([]string{"g"}), outputValues[2])
}
