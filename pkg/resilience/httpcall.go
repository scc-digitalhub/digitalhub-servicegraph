// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package resilience

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"
)

// DefaultRetryOn lists the response statuses retried when none are configured.
var DefaultRetryOn = []int{500, 502, 503, 504}

// RetryPolicy says when and how often an HTTP call is repeated.
type RetryPolicy struct {
	// MaxRetries is the number of attempts after the first one.
	MaxRetries int
	// Backoff is the wait before the first retry; it doubles on each retry,
	// up to MaxBackoff.
	Backoff    time.Duration
	MaxBackoff time.Duration
	// RetryOn lists the response statuses that are retried. Connection
	// failures and timeouts are always retried.
	RetryOn []int
}

// Response is the outcome of an HTTP call whose body has been read.
type Response struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

// Do performs an HTTP call with retries. newRequest is called for every
// attempt, because a request and its body cannot be sent twice. onRetry, if
// not nil, is told about every retry before the wait.
//
// It returns the last response, whatever its status, or the last error when
// no response was received. Cancelling ctx stops the retries.
func Do(ctx context.Context, client *http.Client, newRequest func() (*http.Request, error), policy RetryPolicy,
	onRetry func(attempt int, backoff time.Duration, cause error)) (*Response, error) {
	backoff := policy.Backoff
	if backoff <= 0 {
		backoff = 100 * time.Millisecond
	}
	maxBackoff := policy.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = 10 * time.Second
	}

	for attempt := 1; ; attempt++ {
		req, err := newRequest()
		if err != nil {
			return nil, err
		}
		response, err := doOnce(client, req)
		retryable := err != nil || slices.Contains(policy.RetryOn, response.StatusCode)
		if !retryable || attempt > policy.MaxRetries || ctx.Err() != nil {
			return response, err
		}
		cause := err
		if cause == nil {
			cause = fmt.Errorf("retryable status code: %d", response.StatusCode)
		}
		if onRetry != nil {
			onRetry(attempt, backoff, cause)
		}
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// doOnce performs a single attempt and reads the whole response body.
func doOnce(client *http.Client, req *http.Request) (*Response, error) {
	resp, err := client.Do(req)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	return &Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: body}, nil
}
