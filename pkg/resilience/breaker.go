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
// A Breaker is safe for concurrent use. A nil *Breaker lets every call
// through, so callers need not check whether one is configured.
type Breaker struct {
	threshold int
	reset     time.Duration
	onState   func(State)
	now       func() time.Time

	mu       sync.Mutex
	state    State
	failures int
	openedAt time.Time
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
// must be followed by Record.
func (b *Breaker) Allow() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case Closed:
		return true
	case Open:
		if b.now().Sub(b.openedAt) < b.reset {
			return false
		}
		// The service has had its rest: this caller makes the trial call.
		b.setState(HalfOpen)
		return true
	default: // HalfOpen: the trial call is still in progress
		return false
	}
}

// Record reports the outcome of a call that Allow let through.
func (b *Breaker) Record(success bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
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
// produced an outcome (its caller went away). It counts neither as a success
// nor as a failure; a trial call that is abandoned leaves the circuit open
// and due for another trial.
func (b *Breaker) Abandon() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == HalfOpen {
		b.setState(Open)
	}
}

// RecordOutcome reports the outcome of a call that Allow let through, taking
// into account why the call's context ended, if it did:
//
//   - the caller cancelled (it went away): the call says nothing about the
//     service and is abandoned;
//   - the caller's deadline expired while the call was in progress: the
//     service did not answer in time, which is a failure whatever the call
//     returned;
//   - otherwise serviceFailed decides.
func (b *Breaker) RecordOutcome(ctx context.Context, serviceFailed bool) {
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			b.Abandon()
			return
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			b.Record(false)
			return
		}
	}
	b.Record(!serviceFailed)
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
	if b.onState != nil {
		b.onState(state)
	}
}
