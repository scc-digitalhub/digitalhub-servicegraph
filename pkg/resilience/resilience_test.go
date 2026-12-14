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

func TestBreaker_OpensAfterConsecutiveFailuresAndRecovers(t *testing.T) {
	var states []State
	b := NewBreaker(&BreakerConfig{FailureThreshold: 3, ResetTimeout: 10}, func(s State) { states = append(states, s) })
	now := time.Unix(1000, 0)
	b.now = func() time.Time { return now }

	// Failures interrupted by a success do not add up.
	for _, ok := range []bool{false, false, true, false, false} {
		if !b.Allow() {
			t.Fatal("a closed circuit must allow calls")
		}
		b.Record(ok)
	}
	if b.State() != Closed {
		t.Fatal("the circuit opened although the failures were not consecutive")
	}
	b.Allow()
	b.Record(false) // third consecutive failure
	if b.State() != Open || b.Allow() {
		t.Fatal("the circuit must be open and reject calls")
	}

	// After the reset timeout exactly one trial call is let through.
	now = now.Add(11 * time.Second)
	if !b.Allow() {
		t.Fatal("a trial call must be allowed after the reset timeout")
	}
	if b.Allow() {
		t.Fatal("only one trial call may be in progress")
	}
	b.Record(false) // the trial failed: open for another period
	if b.State() != Open || b.Allow() {
		t.Fatal("a failed trial must leave the circuit open")
	}

	now = now.Add(11 * time.Second)
	if !b.Allow() {
		t.Fatal("a second trial must be allowed")
	}
	b.Record(true)
	if b.State() != Closed || !b.Allow() {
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
	b.Allow()
	b.Record(false)
	now = now.Add(2 * time.Second)
	if !b.Allow() {
		t.Fatal("trial expected")
	}
	b.Abandon()
	if !b.Allow() {
		t.Fatal("after an abandoned trial another one must be allowed")
	}
	// Abandoning a call on a closed circuit changes nothing.
	b.Record(true)
	b.Allow()
	b.Abandon()
	if b.State() != Closed {
		t.Fatal("an abandoned call must not open a closed circuit")
	}
}

func TestBreaker_NilAllowsEverything(t *testing.T) {
	var b *Breaker
	if !b.Allow() || b.State() != Closed {
		t.Fatal("no breaker means every call goes through")
	}
	b.Record(false)
	b.Abandon()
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
