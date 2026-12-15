// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package resilience provides the failure-handling building blocks shared by
// the nodes and sinks that call external services: a circuit breaker and an
// HTTP call with retries.
package resilience

import (
	"context"
	"errors"
	"sync"
	"time"
)

// BreakerConfig is the "circuit_breaker" section of a node spec.
type BreakerConfig struct {
	// FailureThreshold is the number of consecutive failed calls after which
	// the circuit opens.
	FailureThreshold int `json:"failure_threshold"`
	// ResetTimeout is how long, in seconds, the circuit stays open before one
	// trial call is let through (default 30).
	ResetTimeout int `json:"reset_timeout,omitempty"`
}

// DefaultResetTimeout is the reset timeout, in seconds, used when none is set.
const DefaultResetTimeout = 30

// Validate checks the configuration and applies defaults. A nil
// configuration (no circuit breaker) is valid.
func (c *BreakerConfig) Validate() error {
	if c == nil {
		return nil
	}
	if c.FailureThreshold < 1 {
		return errors.New("circuit_breaker.failure_threshold must be at least 1")
	}
	if c.ResetTimeout < 0 {
		return errors.New("circuit_breaker.reset_timeout must not be negative")
	}
	if c.ResetTimeout == 0 {
		c.ResetTimeout = DefaultResetTimeout
	}
	return nil
}

// State is the state of a circuit breaker.
type State int

const (
	// Closed: calls go through.
	Closed State = iota
	// Open: calls are rejected without reaching the service.
	Open
	// HalfOpen: the reset timeout has passed and one trial call is in
	// progress; its outcome closes or re-opens the circuit.
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Open:
		return "open"
	case HalfOpen:
		return "half-open"
	}
	return "closed"
}

// ErrOpen is the error reported for a call rejected by an open circuit.
var ErrOpen = errors.New("circuit breaker is open: the service is failing and is not being called")

// Breaker is a circuit breaker for the calls to one service. After
// FailureThreshold consecutive failures it opens: calls fail immediately
// instead of waiting for a service that is down, which also gives the service
// room to recover. After ResetTimeout one trial call is allowed; if it
// succeeds the circuit closes, otherwise it stays open for another period.
//
// Every call Allow lets through gets a Ticket, which names the breaker's
// state at that moment (its generation; every state change starts a new
// one). An outcome counts only for the generation of its ticket: a slow call
// let through while the circuit was closed cannot, when it finally ends,
// close an open circuit, re-open a half-open one, or let a second trial call
// through.
//
// A Breaker is safe for concurrent use. A nil *Breaker lets every call
// through, so callers need not check whether one is configured.
type Breaker struct {
	threshold int
	reset     time.Duration
	onState   func(State)
	now       func() time.Time

	mu         sync.Mutex
	state      State
	generation uint64
	failures   int
	openedAt   time.Time
}

// Ticket is what Allow gives a call it lets through; the call's outcome is
// reported with it (Record, Abandon, RecordOutcome).
type Ticket struct {
	generation uint64
}

// NewBreaker returns a breaker for the configuration, or nil when cfg is nil.
// onState, if not nil, is called on every state change.
func NewBreaker(cfg *BreakerConfig, onState func(State)) *Breaker {
	if cfg == nil {
		return nil
	}
	reset := cfg.ResetTimeout
	if reset <= 0 {
		reset = DefaultResetTimeout
	}
	return &Breaker{
		threshold: max(cfg.FailureThreshold, 1),
		reset:     time.Duration(reset) * time.Second,
		onState:   onState,
		now:       time.Now,
	}
}

// Allow reports whether a call may be made now. Every call that was allowed
// must be followed by Record, Abandon or RecordOutcome with the ticket.
func (b *Breaker) Allow() (Ticket, bool) {
	if b == nil {
		return Ticket{}, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case Closed:
		return Ticket{b.generation}, true
	case Open:
		if b.now().Sub(b.openedAt) < b.reset {
			return Ticket{}, false
		}
		// The service has had its rest: this caller makes the trial call.
		b.setState(HalfOpen)
		return Ticket{b.generation}, true
	default: // HalfOpen: the trial call is still in progress
		return Ticket{}, false
	}
}

// Record reports the outcome of a call that Allow let through. It is ignored
// when the breaker has changed state since the call was let through.
func (b *Breaker) Record(t Ticket, success bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.generation != b.generation {
		return
	}
	if success {
		b.failures = 0
		if b.state != Closed {
			b.setState(Closed)
		}
		return
	}
	b.failures++
	if b.state == HalfOpen || (b.state == Closed && b.failures >= b.threshold) {
		b.openedAt = b.now()
		b.setState(Open)
	}
}

// Abandon reports that a call Allow let through was given up before it
// produced an outcome (its caller went away, or it never had a fair chance).
// It counts neither as a success nor as a failure; an abandoned trial call
// leaves the circuit open and due for another trial.
func (b *Breaker) Abandon(t Ticket) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.generation == b.generation && b.state == HalfOpen {
		b.setState(Open)
	}
}

// Call describes a call made through the breaker, for RecordOutcome.
type Call struct {
	// Ticket is what Allow returned for the call.
	Ticket Ticket
	// Ctx is the context the call ran under.
	Ctx context.Context
	// Started is when the call started.
	Started time.Time
	// BudgetStart is when the time budget that Ctx's deadline ends began
	// (for an event, when it entered the flow); zero if unknown.
	BudgetStart time.Time
	// AttemptTimeout is the caller's own time limit for one attempt; zero if
	// none.
	AttemptTimeout time.Duration
}

// RecordOutcome reports the outcome of a call that Allow let through.
// serviceFailed says whether the call failed because of the service.
//
//   - A call that did not fail because of the service is a success, even if
//     its context ended just as it returned.
//   - A failure while the call's context was cancelled (the caller went
//     away) says nothing about the service: the call is abandoned.
//   - A failure after the call's deadline passed counts only if the call had
//     a fair chance: at least its own attempt timeout, or half of the time
//     budget the deadline ends, whichever is less. A call that started with
//     only a sliver of time left (because earlier steps used up the rest) is
//     abandoned, so a slow step cannot open the circuit of the steps after
//     it.
//   - Any other failure counts.
func (b *Breaker) RecordOutcome(c Call, serviceFailed bool) {
	if !serviceFailed {
		b.Record(c.Ticket, true)
		return
	}
	if c.Ctx != nil {
		switch err := c.Ctx.Err(); {
		case errors.Is(err, context.Canceled):
			b.Abandon(c.Ticket)
			return
		case errors.Is(err, context.DeadlineExceeded):
			if !c.hadFairChance() {
				b.Abandon(c.Ticket)
				return
			}
		}
	}
	b.Record(c.Ticket, false)
}

// hadFairChance reports whether a call cut off by its deadline had enough
// time for its failure to be blamed on the service.
func (c Call) hadFairChance() bool {
	deadline, ok := c.Ctx.Deadline()
	if !ok || c.Started.IsZero() {
		return true
	}
	need := c.AttemptTimeout
	if !c.BudgetStart.IsZero() && deadline.After(c.BudgetStart) {
		if half := deadline.Sub(c.BudgetStart) / 2; need <= 0 || half < need {
			need = half
		}
	}
	if need <= 0 {
		return true
	}
	return deadline.Sub(c.Started) >= need
}

// State returns the current state.
func (b *Breaker) State() State {
	if b == nil {
		return Closed
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *Breaker) setState(state State) {
	b.state = state
	b.generation++
	if b.onState != nil {
		b.onState(state)
	}
}
