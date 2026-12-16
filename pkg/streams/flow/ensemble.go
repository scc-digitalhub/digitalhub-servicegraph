// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"container/list"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// BranchErrorPolicy says what an ensemble does when a branch fails (produces
// an error event) or produces no result at all.
type BranchErrorPolicy string

const (
	// FailFast fails the whole ensemble with the error of the first failed
	// branch. This is the default.
	FailFast BranchErrorPolicy = "fail_fast"
	// Partial merges the results of the branches that succeeded. The ensemble
	// fails only when no branch succeeded.
	Partial BranchErrorPolicy = "partial"
)

// FailedBranchesHeader is set on the result of an ensemble running with the
// Partial policy when some branches did not contribute; its value is the
// comma-separated list of their names.
const FailedBranchesHeader = "X-Ensemble-Failed-Branches"

// DefaultMaxPending is the default bound on the number of events an ensemble
// holds while waiting for branch results.
const DefaultMaxPending = 1024

// EnsembleSpec is the configuration of an ensemble node ("config.spec").
type EnsembleSpec struct {
	// MergeMode is "concat", "concat_template" or "expr".
	MergeMode string `json:"merge_mode"`
	// Template is the Go text template used by "concat_template".
	Template string `json:"template,omitempty"`
	// Expr is the CEL expression used by "expr": it produces the merged body
	// from "results", the list of the bodies of the branch results (see
	// expr.MergeVars).
	Expr string `json:"expr,omitempty"`
	// mergeProgram is Expr, compiled.
	mergeProgram *expr.Program
	// OnError is the branch failure policy: "fail_fast" (default) or "partial".
	OnError BranchErrorPolicy `json:"on_error,omitempty"`
	// JoinTimeoutMs bounds how long the ensemble waits for all the branch
	// results of one event; when it expires the missing branches count as
	// failed. 0 (default) waits without a time limit.
	JoinTimeoutMs int `json:"join_timeout_ms,omitempty"`
	// Name is the label of the node, which the errors of the merge name.
	Name string `json:"-"`
	// MaxPending bounds the number of events waiting for branch results
	// (default 1024). When it is exceeded the oldest waiting event is resolved
	// as if its join timeout had expired, so a branch that loses events cannot
	// make the ensemble grow without bound.
	MaxPending int `json:"max_pending,omitempty"`
}

// ParseEnsembleSpec decodes (strictly) and validates an ensemble node spec and
// applies defaults.
func ParseEnsembleSpec(spec map[string]any) (*EnsembleSpec, error) {
	if spec == nil {
		return nil, errors.New("ensemble node must have merge_mode in config spec")
	}
	if _, ok := spec["merge_mode"].(string); !ok {
		return nil, errors.New("ensemble node must have merge_mode in config spec")
	}
	parsed := &EnsembleSpec{}
	if err := util.Convert(spec, parsed); err != nil {
		return nil, fmt.Errorf("invalid ensemble node spec: %w", err)
	}
	parsed.MergeMode = strings.ToLower(parsed.MergeMode)
	switch parsed.MergeMode {
	case "concat":
	case "concat_template":
		if _, ok := spec["template"].(string); !ok {
			return nil, errors.New("ensemble node with concat_template merge mode must have template in config spec")
		}
		if _, err := BuildConcatTemplate(parsed.Template); err != nil {
			return nil, fmt.Errorf("ensemble node has an invalid template: %w", err)
		}
	case "expr":
		if _, ok := spec["expr"].(string); !ok {
			return nil, errors.New("ensemble node with expr merge mode must have expr in config spec")
		}
		program, err := expr.CompileMerge(parsed.Expr)
		if err != nil {
			return nil, fmt.Errorf("ensemble node has an invalid expr: %w", err)
		}
		parsed.mergeProgram = program
	default:
		return nil, errors.New("ensemble node must have a valid merge mode")
	}
	switch parsed.OnError {
	case "":
		parsed.OnError = FailFast
	case FailFast, Partial:
	default:
		return nil, fmt.Errorf("ensemble node on_error must be %q or %q", FailFast, Partial)
	}
	if parsed.JoinTimeoutMs < 0 {
		return nil, errors.New("ensemble node join_timeout_ms must not be negative")
	}
	if parsed.MaxPending < 0 {
		return nil, errors.New("ensemble node max_pending must not be negative")
	}
	if parsed.MaxPending == 0 {
		parsed.MaxPending = DefaultMaxPending
	}
	return parsed, nil
}

// MergeFunction returns the merge function for the spec's merge mode.
func (s *EnsembleSpec) MergeFunction() func([]any) streams.Event {
	if s.mergeProgram != nil {
		return failFastMerge(exprMerge(s.mergeProgram, s.Name))
	}
	return MergeFunctionFromSpec(map[string]any{"merge_mode": s.MergeMode, "template": s.Template, "expr": s.Expr, "name": s.Name})
}

// Ensemble sends every element of a stream to a fixed number of branches and
// joins the branch results that belong to the same element into one merged
// element.
//
// Results are matched to elements by event ID: every node derives its output
// from its input (streams.Derive), so the outputs of all branches for one
// event carry that event's ID no matter in which order, or how much later,
// each branch delivers them. This is what makes it safe to run branches with
// several workers on a long-lived stream. A branch result that carries no
// known ID (the branch produced an unrelated event, or the elements are not
// events) is matched by arrival order instead.
//
// Arrival-order matching uses strict slots: such a branch is assumed to
// produce one result per element, in order. Every element gets a sequence
// number when it enters the ensemble, and the branch's n-th result goes to
// the n-th element, never to another one: if that element is already
// resolved (by fail_fast, join_timeout_ms or max_pending) or forgotten, the
// result is discarded as late, however late it is. A result the ensemble can
// identify (an error event, which keeps its ID) fills its own element's slot
// only; the branch's other results skip that slot. Nothing is guessed: a
// result the branch never produces cannot be told apart from a late one, so
// after a lost result every later result of the branch is one element off -
// discarded as late when its slot is already resolved, joined with the
// earlier element when that one is still waiting. Every element resolved
// without the branch's result is reported (see OnUnanswered).
//
// Usage:
//
//	ens := NewEnsemble(outlet, n, merge, spec, names)
//	for i := range n { branches[i] = build(ens.Branch(i)) }
//	out := ens.Join(branches...)
type Ensemble struct {
	n          int
	merge      func([]any) streams.Event
	policy     BranchErrorPolicy
	timeout    time.Duration
	maxPending int
	names      []string

	inputs []*PassThrough
	out    *PassThrough

	mu      sync.Mutex
	pending *list.List              // *group, oldest first
	byID    map[streams.ID][]*group // groups waiting, by event ID
	// resolved remembers the IDs of recently resolved events (a bounded
	// window, oldest overwritten first) so that a result arriving after its
	// event was resolved - late, or a duplicate - is recognised and discarded
	// instead of being attached to another event.
	resolved     map[streams.ID]resolvedEntry
	resolvedRing []streams.ID
	resolvedNext int
	dropped      uint64 // branch results that matched no element
	late         uint64 // branch results for an already resolved event

	// correlating[i] is set once branch i has delivered a result (other than
	// a passed-through error event) carrying the ID of one of the ensemble's
	// events: its results are then matched
	// by ID only, and a result with an ID the ensemble does not know (or no
	// longer remembers) is discarded instead of being matched by arrival
	// order.
	correlating []bool

	// Arrival-order matching. Every element gets a sequence number (seq);
	// next[i] is the sequence number of the element the next result of
	// branch i, matched by arrival order, belongs to. bySeq holds the
	// waiting elements, history the recently resolved ones (a window of the
	// same size as the memory of resolved IDs).
	seq     uint64
	next    []uint64
	inOrder []bool // branch i has delivered a result matched by arrival order
	// arrival[i] is set (MarkArrivalOrder) when branch i is known not to
	// carry event IDs through, whether or not it has delivered anything.
	arrival []bool
	// filled[i] holds the sequence numbers, not yet reached by next[i], of
	// the elements whose slot a result carrying their ID has filled: the
	// branch's other results skip them, even once the element has dropped
	// out of the history window.
	filled  []map[uint64]struct{}
	bySeq   map[uint64]*group
	history []*group

	// unanswered counts, since the last log line about it, the elements
	// resolved without the result of a branch matched by arrival order;
	// onUnanswered, if set, is called for each with the branch's name.
	unanswered        uint64
	unansweredLogTime time.Time
	onUnanswered      func(branch string)

	// evicted counts the events resolved by the pending limit since the
	// last log line about it (see noteEviction).
	evicted      uint64
	evictLogTime time.Time

	logger *slog.Logger
}

// group is one element waiting for its branch results.
type group struct {
	id       streams.ID // "" when the element cannot be correlated by ID
	seq      uint64
	source   any
	values   []any
	have     []bool
	count    int
	created  time.Time
	elem     *list.Element
	resolved bool
}

// resolvedEntry is what the ensemble remembers about a resolved event ID.
type resolvedEntry struct {
	count int    // occurrences in the window (an ID can be reused)
	seq   uint64 // sequence number of the latest element with this ID
}

// NewEnsemble creates the ensemble and starts distributing the elements of
// outlet to its n branches. names are the branch names used in error messages
// (indexes are used when nil).
func NewEnsemble(outlet streams.Outlet, n int, merge func([]any) streams.Event, spec *EnsembleSpec, names []string) *Ensemble {
	if n < 1 {
		panic(fmt.Errorf("ensemble needs at least one branch, got %d", n))
	}
	if spec == nil {
		spec = &EnsembleSpec{}
	}
	e := &Ensemble{
		n:           n,
		merge:       merge,
		policy:      spec.OnError,
		timeout:     time.Duration(spec.JoinTimeoutMs) * time.Millisecond,
		maxPending:  spec.MaxPending,
		names:       make([]string, n),
		inputs:      make([]*PassThrough, n),
		out:         NewPassThrough(),
		pending:     list.New(),
		byID:        map[streams.ID][]*group{},
		resolved:    map[streams.ID]resolvedEntry{},
		correlating: make([]bool, n),
		next:        make([]uint64, n),
		inOrder:     make([]bool, n),
		arrival:     make([]bool, n),
		filled:      make([]map[uint64]struct{}, n),
		bySeq:       map[uint64]*group{},
		logger:      slog.Default().With(slog.String("node", "ensemble")),
	}
	if e.policy == "" {
		e.policy = FailFast
	}
	if e.maxPending <= 0 {
		e.maxPending = DefaultMaxPending
	}
	e.resolvedRing = make([]streams.ID, max(4*e.maxPending, 1024))
	e.history = make([]*group, len(e.resolvedRing))
	for i := range e.inputs {
		e.inputs[i] = NewPassThrough()
		e.names[i] = strconv.Itoa(i)
		if i < len(names) && names[i] != "" {
			e.names[i] = names[i]
		}
	}
	go e.distribute(outlet)
	return e
}

// OnUnanswered sets a function called, with the branch's name, for every
// element resolved without the result of a branch matched by arrival order:
// the branch is late, or has lost a result and is out of step. It must be
// called before Join.
func (e *Ensemble) OnUnanswered(fn func(branch string)) {
	e.onUnanswered = fn
}

// MarkArrivalOrder declares that the results of branch i do not carry event
// IDs (it contains a WebSocket node): its unanswered elements are reported
// even before it has delivered anything. It must be called before Join.
func (e *Ensemble) MarkArrivalOrder(i int) {
	e.arrival[i] = true
}

// Branch returns the stream feeding branch i.
func (e *Ensemble) Branch(i int) streams.Flow {
	return e.inputs[i]
}

// distribute registers every incoming element and hands it to all branches.
func (e *Ensemble) distribute(outlet streams.Outlet) {
	for element := range outlet.Out() {
		e.register(element)
		for _, in := range e.inputs {
			in.In() <- element
		}
	}
	for _, in := range e.inputs {
		close(in.In())
	}
}

func (e *Ensemble) register(element any) {
	g := &group{
		source:  element,
		values:  make([]any, e.n),
		have:    make([]bool, e.n),
		created: time.Now(),
	}
	if ev, ok := element.(streams.Event); ok && ev != nil {
		g.id = ev.GetID()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	g.seq = e.seq
	e.seq++
	e.bySeq[g.seq] = g
	g.elem = e.pending.PushBack(g)
	if g.id != "" {
		e.byID[g.id] = append(e.byID[g.id], g)
	}
	// Keep the number of waiting elements bounded.
	for e.pending.Len() > e.maxPending {
		e.noteEviction()
		e.resolve(e.pending.Front().Value.(*group))
	}
}

// evictionLogInterval is the minimum time between two log lines about events
// resolved by the pending limit.
const evictionLogInterval = 10 * time.Second

// noteEviction counts an event resolved by the pending limit and logs a
// summary at most every evictionLogInterval: once the limit is reached, every
// new event evicts one, and a line per event would flood the log.
func (e *Ensemble) noteEviction() {
	e.evicted++
	if time.Since(e.evictLogTime) < evictionLogInterval {
		return
	}
	e.logger.Warn("Ensemble pending limit reached; resolving the oldest waiting events without all branch results",
		slog.Int("max_pending", e.maxPending),
		slog.Uint64("resolved_since_last_report", e.evicted))
	e.evicted = 0
	e.evictLogTime = time.Now()
}

// Join starts collecting the results of the given branch outputs (one per
// branch, in branch order) and returns the stream of merged results. The
// returned stream closes when all branches have closed.
func (e *Ensemble) Join(branches ...streams.Flow) streams.Flow {
	if len(branches) != e.n {
		panic(fmt.Errorf("ensemble has %d branches, Join got %d", e.n, len(branches)))
	}
	var readers sync.WaitGroup
	for i, branch := range branches {
		readers.Add(1)
		go func(i int, outlet streams.Outlet) {
			defer readers.Done()
			for value := range outlet.Out() {
				e.deliver(i, value)
			}
		}(i, branch)
	}

	stopSweeper := make(chan struct{})
	if e.timeout > 0 {
		go e.sweep(stopSweeper)
	}

	go func() {
		readers.Wait()
		close(stopSweeper)
		// The branches are done: nothing more can arrive for what is still
		// waiting.
		e.mu.Lock()
		for e.pending.Len() > 0 {
			e.resolve(e.pending.Front().Value.(*group))
		}
		dropped, late, evicted, unanswered := e.dropped, e.late, e.evicted, e.unanswered
		e.mu.Unlock()
		if unanswered > 0 {
			e.logger.Warn("Ensemble resolved events without the result of a branch matched by arrival order",
				slog.Uint64("events_since_last_report", unanswered))
		}
		if evicted > 0 {
			e.logger.Warn("Ensemble pending limit reached; resolved the oldest waiting events without all branch results",
				slog.Int("max_pending", e.maxPending),
				slog.Uint64("resolved_since_last_report", evicted))
		}
		if dropped > 0 || late > 0 {
			e.logger.Warn("Ensemble discarded branch results",
				slog.Uint64("matching_no_waiting_event", dropped),
				slog.Uint64("for_already_resolved_events", late))
		}
		close(e.out.In())
	}()
	return e.out
}

// deliver records the result of branch i and emits the merged result when the
// event it belongs to is complete.
func (e *Ensemble) deliver(i int, value any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	g, stale := e.match(i, value)
	if stale {
		// The event this result belongs to was already resolved (join
		// timeout, pending limit) or already has a result from this branch.
		if e.late++; e.late == 1 {
			e.logger.Warn("Ensemble branch delivered a result for an event that is already resolved; discarding (further occurrences are counted)",
				slog.String("branch", e.names[i]))
		}
		return
	}
	if g == nil {
		// Nothing is waiting for a result from this branch.
		if e.dropped++; e.dropped == 1 {
			e.logger.Warn("Ensemble branch produced a result that matches no waiting event; discarding (further occurrences are counted)",
				slog.String("branch", e.names[i]))
		}
		return
	}
	g.values[i] = value
	g.have[i] = true
	g.count++
	// With fail_fast the first failure decides: the event is resolved at
	// once instead of waiting for the slowest branch; the other branches'
	// results for it are discarded as late when they come.
	if g.count == e.n || (e.policy == FailFast && streams.IsError(value)) {
		e.resolve(g)
	}
}

// match finds the waiting element a result of branch i belongs to.
//
// A result carrying the ID of an event the ensemble knows is matched by that
// ID only: to the waiting event, or - when that event is already resolved or
// already has this branch's result - to nothing (stale).
//
// A result with an unknown ID is stale too when it can only be a result of
// this ensemble's events that has been forgotten: when it descends from an
// admitted event (it has an origin), or when its branch has already shown
// that it preserves event IDs. Only the remaining results - from branches
// that do not derive their output from their input, like the WebSocket
// node, or that are not events - are matched by arrival order (see
// matchInOrder).
func (e *Ensemble) match(i int, value any) (g *group, stale bool) {
	if ev, ok := value.(streams.Event); ok && ev != nil {
		id := ev.GetID()
		// An error event says nothing about how the branch treats IDs:
		// nodes pass error events through unchanged, even nodes whose own
		// results are new events (the WebSocket node).
		preservesIDs := !streams.IsError(ev)
		if waiting, known := e.byID[id]; known {
			e.correlating[i] = e.correlating[i] || preservesIDs
			for _, g := range waiting {
				if !g.have[i] {
					e.fill(i, g.seq)
					return g, false
				}
			}
			return nil, true // duplicate result for a waiting event
		}
		if entry, known := e.resolved[id]; known {
			e.correlating[i] = e.correlating[i] || preservesIDs
			// The branch's result for this element has come, late: its
			// slot is filled, so the branch's other results skip it.
			if g := e.slot(entry.seq); g != nil && g.id == id {
				g.have[i] = true
			}
			e.fill(i, entry.seq)
			return nil, true // late result for a resolved event
		}
		if e.correlating[i] || ev.GetOrigin() != nil {
			return nil, true // late result for an event no longer remembered
		}
	}
	return e.matchInOrder(i)
}

// matchInOrder matches a result of branch i by arrival order: it belongs to
// element next[i]. Slots already filled by a result carrying the element's ID
// are skipped. A result whose element is resolved or forgotten is late
// (stale); a result with no element left (the branch produced more results
// than it received elements) matches nothing (nil).
func (e *Ensemble) matchInOrder(i int) (g *group, stale bool) {
	e.inOrder[i] = true
	for e.next[i] < e.seq {
		if _, ok := e.filled[i][e.next[i]]; ok {
			delete(e.filled[i], e.next[i])
			e.next[i]++
			continue
		}
		g := e.slot(e.next[i])
		if g != nil && g.have[i] {
			e.next[i]++
			continue
		}
		e.next[i]++
		if g == nil || g.resolved {
			return nil, true
		}
		return g, false
	}
	return nil, false
}

// fill records that the slot of element seq has been filled, for branch i,
// by a result carrying the element's ID (see matchInOrder). Branches that
// carry IDs through, and slots the branch is already past, need no record;
// the records are bounded by the history window.
func (e *Ensemble) fill(i int, seq uint64) {
	if e.correlating[i] || seq < e.next[i] {
		return
	}
	if e.filled[i] == nil {
		e.filled[i] = map[uint64]struct{}{}
	}
	if len(e.filled[i]) < len(e.history) {
		e.filled[i][seq] = struct{}{}
	}
}

// slot returns the element with sequence number seq, waiting or recently
// resolved, or nil if the ensemble no longer remembers it.
func (e *Ensemble) slot(seq uint64) *group {
	if g, ok := e.bySeq[seq]; ok {
		return g
	}
	if g := e.history[seq%uint64(len(e.history))]; g != nil && g.seq == seq {
		return g
	}
	return nil
}

// noteUnanswered reports the branches matched by arrival order that have not
// delivered g's result as g is resolved. The log is a summary at most every
// evictionLogInterval.
func (e *Ensemble) noteUnanswered(g *group) {
	for i := range g.have {
		if g.have[i] || !(e.inOrder[i] || e.arrival[i]) || e.correlating[i] {
			continue
		}
		e.unanswered++
		if e.onUnanswered != nil {
			e.onUnanswered(e.names[i])
		}
		if time.Since(e.unansweredLogTime) >= evictionLogInterval {
			e.logger.Warn("Ensemble resolved an event without the result of a branch matched by arrival order; the branch is late, or has lost a result and is now out of step",
				slog.String("branch", e.names[i]),
				slog.Uint64("events_since_last_report", e.unanswered))
			e.unanswered = 0
			e.unansweredLogTime = time.Now()
		}
	}
}

// remember records id as recently resolved, forgetting the oldest entry of
// the window when it is full.
func (e *Ensemble) remember(id streams.ID, seq uint64) {
	if old := e.resolvedRing[e.resolvedNext]; old != "" {
		entry := e.resolved[old]
		if entry.count--; entry.count <= 0 {
			delete(e.resolved, old)
		} else {
			e.resolved[old] = entry
		}
	}
	e.resolvedRing[e.resolvedNext] = id
	e.resolvedNext = (e.resolvedNext + 1) % len(e.resolvedRing)
	entry := e.resolved[id]
	entry.count++
	entry.seq = seq
	e.resolved[id] = entry
}

// sweep resolves elements that have waited longer than the join timeout.
func (e *Ensemble) sweep(stop <-chan struct{}) {
	interval := max(e.timeout/4, 5*time.Millisecond)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			e.mu.Lock()
			for e.pending.Len() > 0 {
				oldest := e.pending.Front().Value.(*group)
				if time.Since(oldest.created) < e.timeout {
					break
				}
				e.resolve(oldest)
			}
			e.mu.Unlock()
		}
	}
}

// resolve removes g from the waiting set and emits its result downstream. It
// is called with the lock held; emitting under the lock keeps results in
// completion order and propagates back-pressure to the branches and upstream.
func (e *Ensemble) resolve(g *group) {
	e.pending.Remove(g.elem)
	if g.id != "" {
		waiting := e.byID[g.id]
		for k, other := range waiting {
			if other == g {
				waiting = append(waiting[:k], waiting[k+1:]...)
				break
			}
		}
		if len(waiting) == 0 {
			delete(e.byID, g.id)
		} else {
			e.byID[g.id] = waiting
		}
		e.remember(g.id, g.seq)
	}
	delete(e.bySeq, g.seq)
	e.noteUnanswered(g)
	result := e.result(g)
	// Keep what arrival-order matching needs (which branches delivered),
	// not the element and its results.
	g.resolved = true
	g.source, g.values = nil, nil
	e.history[g.seq%uint64(len(e.history))] = g
	if result != nil {
		e.out.In() <- result
	}
}

// result computes what the ensemble emits for g according to the policy.
func (e *Ensemble) result(g *group) any {
	source, _ := g.source.(streams.Event)

	var firstError streams.Event
	var failed []string
	succeeded := 0
	values := make([]any, e.n)
	for i := range values {
		switch {
		case !g.have[i]:
			failed = append(failed, e.names[i])
		case streams.IsError(g.values[i]):
			if firstError == nil {
				firstError = g.values[i].(streams.Event)
			}
			failed = append(failed, e.names[i])
		default:
			values[i] = g.values[i]
			succeeded++
		}
	}

	if len(failed) > 0 && (e.policy == FailFast || succeeded == 0) {
		if firstError != nil {
			return firstError
		}
		// No branch reported an error: some simply produced nothing in time.
		err := fmt.Errorf("ensemble: no result from branch %s", strings.Join(failed, ", "))
		return streams.NewErrorEventFrom(source, err, http.StatusGatewayTimeout)
	}

	merged := e.merge(values)
	if merged == nil {
		return nil
	}
	if len(failed) > 0 && !streams.IsError(merged) {
		// Partial result: say which branches are missing.
		headers := merged.GetHeaders()
		if headers == nil {
			headers = map[string]string{}
		}
		headers[FailedBranchesHeader] = strings.Join(failed, ",")
		if marked, err := streams.Derive(merged).
			WithBody(merged.GetBody()).
			WithHeaders(headers).
			WithStatus(merged.GetStatus()).
			Build(); err == nil {
			merged = marked
		}
	}
	// The merged event continues the processing of the source event, so an
	// enclosing ensemble can correlate it in turn.
	return streams.Inherit(merged, source)
}
