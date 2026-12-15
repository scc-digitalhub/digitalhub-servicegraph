// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"fmt"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// OverflowPolicy says what a Buffer does with an element that arrives when
// the buffer is full.
type OverflowPolicy string

const (
	// OverflowBlock makes the upstream wait (back-pressure). Nothing is lost.
	OverflowBlock OverflowPolicy = "block"
	// OverflowDropNewest discards the arriving element.
	OverflowDropNewest OverflowPolicy = "drop_newest"
	// OverflowDropOldest discards the element that has waited longest and
	// accepts the arriving one. This keeps the buffer's content fresh, which
	// is what a live stream needs when its consumer is slower than its source.
	OverflowDropOldest OverflowPolicy = "drop_oldest"
)

// ParseOverflowPolicy validates a policy name; the empty string means block.
func ParseOverflowPolicy(name string) (OverflowPolicy, error) {
	switch OverflowPolicy(name) {
	case "":
		return OverflowBlock, nil
	case OverflowBlock, OverflowDropNewest, OverflowDropOldest:
		return OverflowPolicy(name), nil
	}
	return "", fmt.Errorf("unknown overflow policy %q (expected %q, %q or %q)",
		name, OverflowBlock, OverflowDropNewest, OverflowDropOldest)
}

// Buffer is a bounded queue between two stages of a flow.
//
//	in  -- 1 -- 2 -- 3 -- 4 -- 5 --     (fast producer)
//	         [ 3 | 4 | 5 ]              size 3, drop_oldest: 1 and 2 were dropped
//	out ---------- 3 ---------- 4 --    (slow consumer)
//
// Without a buffer every stage hands its element directly to the next one, so
// a slow stage holds back everything upstream of it. A Buffer decouples the
// two sides: it absorbs bursts up to its size and, when full, applies its
// overflow policy. The buffer never holds more than its size.
//
// Error events (status >= 400) have priority over ordinary events: an
// arriving error event takes the place of the oldest ordinary event, and an
// ordinary event never displaces an error event. Only when the buffer is full
// of error events is the overflow policy applied to them as well, so a
// failure is lost to overflow only when nothing but failures is waiting.
//
// When the input closes, the elements still waiting are delivered before the
// output closes.
type Buffer struct {
	in     chan any
	out    chan any
	size   int
	policy OverflowPolicy
	// OnDepth, when set, is called with the number of waiting elements every
	// time it changes; OnDrop is called with every dropped element. Both are
	// called from the buffer's goroutine and must not block.
	onDepth func(int)
	onDrop  func(any)
}

// Verify Buffer satisfies the Flow interface.
var _ streams.Flow = (*Buffer)(nil)

// NewBuffer returns a running Buffer holding at most size elements (at least
// one). onDepth and onDrop may be nil.
func NewBuffer(size int, policy OverflowPolicy, onDepth func(int), onDrop func(any)) *Buffer {
	if size < 1 {
		size = 1
	}
	if policy == "" {
		policy = OverflowBlock
	}
	b := &Buffer{
		in:      make(chan any),
		out:     make(chan any),
		size:    size,
		policy:  policy,
		onDepth: onDepth,
		onDrop:  onDrop,
	}
	go b.stream()
	return b
}

// Via asynchronously streams data to the given Flow and returns it.
func (b *Buffer) Via(flow streams.Flow) streams.Flow {
	go b.transmit(flow)
	return flow
}

// To streams data to the given Sink and blocks until the Sink has completed
// processing all data.
func (b *Buffer) To(sink streams.Sink) {
	b.transmit(sink)
	sink.AwaitCompletion()
}

// Out returns the output channel of the Buffer.
func (b *Buffer) Out() <-chan any {
	return b.out
}

// In returns the input channel of the Buffer.
func (b *Buffer) In() chan<- any {
	return b.in
}

func (b *Buffer) transmit(inlet streams.Inlet) {
	for element := range b.Out() {
		inlet.In() <- element
	}
	close(inlet.In())
}

// victim chooses what to drop when element arrives at a full buffer: the
// index of a queued element to remove, or -1 to drop element itself.
func (b *Buffer) victim(queue []any, element any) int {
	oldestOrdinary := -1
	for i, queued := range queue {
		if !streams.IsError(queued) {
			oldestOrdinary = i
			break
		}
	}
	arrivingIsError := streams.IsError(element)
	switch {
	case arrivingIsError && oldestOrdinary >= 0:
		// A failure displaces an ordinary event, whatever the policy.
		return oldestOrdinary
	case arrivingIsError:
		// Only failures are waiting: the policy applies to them.
		if b.policy == OverflowDropOldest {
			return 0
		}
		return -1
	case b.policy == OverflowDropOldest:
		// -1 when only failures are waiting: they are kept.
		return oldestOrdinary
	default: // drop_newest
		return -1
	}
}

func (b *Buffer) stream() {
	var queue []any
	depth := func() {
		if b.onDepth != nil {
			b.onDepth(len(queue))
		}
	}
	drop := func(element any) {
		if b.onDrop != nil {
			b.onDrop(element)
		}
	}

	in := b.in
	for in != nil || len(queue) > 0 {
		// Offer the head of the queue downstream whenever there is one.
		var out chan any
		var head any
		if len(queue) > 0 {
			out, head = b.out, queue[0]
		}
		// With the block policy a full buffer stops reading, which is what
		// pushes back on the producer.
		receive := in
		if b.policy == OverflowBlock && len(queue) >= b.size {
			receive = nil
		}

		select {
		case element, ok := <-receive:
			if !ok {
				in = nil
				continue
			}
			if len(queue) >= b.size {
				victim := b.victim(queue, element)
				if victim < 0 {
					drop(element)
					continue
				}
				drop(queue[victim])
				queue = append(queue[:victim], queue[victim+1:]...)
			}
			queue = append(queue, element)
			depth()
		case out <- head:
			queue[0] = nil
			queue = queue[1:]
			depth()
		}
	}
	close(b.out)
}
