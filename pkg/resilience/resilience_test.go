// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package resilience

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// call lets one call through b and reports its outcome at once.
func call(t *testing.T, b *Breaker, success bool) {
	t.Helper()
	ticket, ok := b.Allow()
	if !ok {
		t.Fatal("the call was rejected")
	}
	b.Record(ticket, success)
}

func allowed(b *Breaker) bool {
	_, ok := b.Allow()
	return ok
}

func TestBreaker_OpensAfterConsecutiveFailuresAndRecovers(t *testing.T) {
	var states []State
	b := NewBreaker(&BreakerConfig{FailureThreshold: 3, ResetTimeout: 10}, func(s State) { states = append(states, s) })
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	// Failures interrupted by a success do not add up.
	for _, ok := range []bool{false, false, true, false, false} {
		call(t, b, ok)
	}
	if b.State() != Closed {
		t.Fatal("the circuit opened although the failures were not consecutive")
	}
	call(t, b, false) // third consecutive failure
	if b.State() != Open || allowed(b) {
		t.Fatal("the circuit must be open and reject calls")
	}

	// After the reset timeout exactly one trial call is let through.
	now = now.Add(11 * time.Second)
	trial, ok := b.Allow()
	if !ok {
		t.Fatal("a trial call must be allowed after the reset timeout")
	}
	if allowed(b) {
		t.Fatal("only one trial call may be in progress")
	}
	b.Record(trial, false) // the trial failed: open for another period
	if b.State() != Open || allowed(b) {
		t.Fatal("a failed trial must leave the circuit open")
	}

	now = now.Add(11 * time.Second)
	call(t, b, true)
	if b.State() != Closed || !allowed(b) {
		t.Fatal("a successful trial must close the circuit")
	}

	want := []State{Open, HalfOpen, Open, HalfOpen, Closed}
	if len(states) != len(want) {
		t.Fatalf("state changes: got %v, want %v", states, want)
	}
	for i := range want {
		if states[i] != want[i] {
			t.Fatalf("state changes: got %v, want %v", states, want)
		}
	}
}

// A trial call whose caller went away must not leave the circuit stuck.
func TestBreaker_AbandonedTrialAllowsAnother(t *testing.T) {
	b := NewBreaker(&BreakerConfig{FailureThreshold: 1, ResetTimeout: 1}, nil)
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }
	call(t, b, false)
	now = now.Add(2 * time.Second)
	trial, ok := b.Allow()
	if !ok {
		t.Fatal("trial expected")
	}
	b.Abandon(trial)
	if !allowed(b) {
		t.Fatal("after an abandoned trial another one must be allowed")
	}
}

// An abandoned call on a closed circuit changes nothing.
func TestBreaker_AbandonOnClosedCircuit(t *testing.T) {
	b := NewBreaker(&BreakerConfig{FailureThreshold: 1, ResetTimeout: 1}, nil)
	ticket, _ := b.Allow()
	b.Abandon(ticket)
	if b.State() != Closed {
		t.Fatal("an abandoned call must not open a closed circuit")
	}
}

// Outcomes of calls let through before the last state change are ignored:
// they describe the service as it was then.
func TestBreaker_IgnoresOutcomesOfEarlierStates(t *testing.T) {
	b := NewBreaker(&BreakerConfig{FailureThreshold: 1, ResetTimeout: 1}, nil)
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	slowOK, _ := b.Allow()   // still running when the circuit opens
	slowGone, _ := b.Allow() // its caller will go away later
	call(t, b, false)        // opens the circuit
	b.Record(slowOK, true)
	if b.State() != Open {
		t.Fatal("a late success of an earlier call closed the circuit without a trial")
	}

	now = now.Add(2 * time.Second)
	trial, ok := b.Allow()
	if !ok {
		t.Fatal("trial expected")
	}
	b.Abandon(slowGone)
	if b.State() != HalfOpen || allowed(b) {
		t.Fatal("a late abandonment of an earlier call let a second trial through")
	}
	b.Record(trial, true)
	if b.State() != Closed {
		t.Fatal("the trial's own success must close the circuit")
	}
}

func TestBreaker_RecordOutcome(t *testing.T) {
	expired := func(budget, left time.Duration) (context.Context, time.Time, time.Time) {
		now := time.Now()
		deadline := now.Add(-time.Millisecond)
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		t.Cleanup(cancel)
		return ctx, deadline.Add(-left), deadline.Add(-budget) // ctx, started, budget start
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	for _, tc := range []struct {
		name          string
		call          func() Call
		serviceFailed bool
		wantOpen      bool
	}{
		{"service failure", func() Call { return Call{Ctx: context.Background()} }, true, true},
		{"success at the deadline", func() Call {
			ctx, started, budget := expired(time.Second, time.Second)
			return Call{Ctx: ctx, Started: started, BudgetStart: budget}
		}, false, false},
		{"caller went away", func() Call { return Call{Ctx: cancelled} }, true, false},
		{"deadline with the whole budget", func() Call {
			ctx, started, budget := expired(time.Second, time.Second)
			return Call{Ctx: ctx, Started: started, BudgetStart: budget, AttemptTimeout: 30 * time.Second}
		}, true, true},
		{"deadline with the attempt timeout", func() Call {
			ctx, started, budget := expired(time.Minute, 2*time.Second)
			return Call{Ctx: ctx, Started: started, BudgetStart: budget, AttemptTimeout: time.Second}
		}, true, true},
		{"deadline with a sliver of the budget", func() Call {
			ctx, started, budget := expired(time.Second, 10*time.Millisecond)
			return Call{Ctx: ctx, Started: started, BudgetStart: budget, AttemptTimeout: 30 * time.Second}
		}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := NewBreaker(&BreakerConfig{FailureThreshold: 1, ResetTimeout: 10}, nil)
			c := tc.call()
			c.Ticket, _ = b.Allow()
			b.RecordOutcome(c, tc.serviceFailed)
			if got := b.State() == Open; got != tc.wantOpen {
				t.Fatalf("open = %v, want %v", got, tc.wantOpen)
			}
		})
	}
}

func TestBreaker_NilAllowsEverything(t *testing.T) {
	var b *Breaker
	ticket, ok := b.Allow()
	if !ok || b.State() != Closed {
		t.Fatal("no breaker means every call goes through")
	}
	b.Record(ticket, false)
	b.Abandon(ticket)
	b.RecordOutcome(Call{Ticket: ticket}, true)
	if NewBreaker(nil, nil) != nil {
		t.Fatal("no configuration means no breaker")
	}
}

func TestBreakerConfig_Validate(t *testing.T) {
	var none *BreakerConfig
	if none.Validate() != nil {
		t.Error("a missing circuit breaker section is valid")
	}
	cfg := &BreakerConfig{FailureThreshold: 5}
	if err := cfg.Validate(); err != nil || cfg.ResetTimeout != DefaultResetTimeout {
		t.Errorf("default reset timeout not applied: %+v %v", cfg, err)
	}
	if (&BreakerConfig{}).Validate() == nil || (&BreakerConfig{FailureThreshold: 1, ResetTimeout: -1}).Validate() == nil {
		t.Error("invalid settings must be rejected")
	}
}

func TestDo_RetriesFailuresAndResendsTheBody(t *testing.T) {
	var calls atomic.Int32
	var lastBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		lastBody.Store(string(body))
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("done"))
	}))
	defer srv.Close()

	newRequest := func() (*http.Request, error) {
		return http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("payload"))
	}
	policy := RetryPolicy{MaxRetries: 5, Backoff: time.Millisecond, RetryOn: DefaultRetryOn}
	retries := 0
	resp, err := Do(context.Background(), srv.Client(), newRequest, policy, func(int, time.Duration, error) { retries++ })
	if err != nil || resp.StatusCode != http.StatusOK || string(resp.Body) != "done" {
		t.Fatalf("expected success after retries, got %+v %v", resp, err)
	}
	if calls.Load() != 3 || retries != 2 || lastBody.Load() != "payload" {
		t.Errorf("calls=%d retries=%d lastBody=%v", calls.Load(), retries, lastBody.Load())
	}

	// Retries exhausted: the last response is returned, not an error.
	calls.Store(-100)
	resp, err = Do(context.Background(), srv.Client(), newRequest, RetryPolicy{MaxRetries: 1, Backoff: time.Millisecond, RetryOn: DefaultRetryOn}, nil)
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected the last 503, got %+v %v", resp, err)
	}

	// A status that is not in RetryOn is not retried.
	notFound := httptest.NewServer(http.NotFoundHandler())
	defer notFound.Close()
	var attempts int
	resp, err = Do(context.Background(), notFound.Client(), func() (*http.Request, error) {
		attempts++
		return http.NewRequest(http.MethodGet, notFound.URL, nil)
	}, policy, nil)
	if err != nil || resp.StatusCode != http.StatusNotFound || attempts != 1 {
		t.Errorf("a 404 must be returned at once: %+v %v attempts=%d", resp, err, attempts)
	}
}
