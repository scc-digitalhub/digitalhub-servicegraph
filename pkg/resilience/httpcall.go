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
	"strconv"
	"strings"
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
// A retried response with a Retry-After header is retried no sooner than
// the header says, within MaxBackoff; when that wait would end after the
// deadline of ctx, the response is returned instead.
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
		var header http.Header
		if cause == nil {
			cause = fmt.Errorf("retryable status code: %d", response.StatusCode)
			header = response.Header
		}
		if !pause(ctx, attempt, backoff, maxBackoff, header, cause, onRetry) {
			return response, nil
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// DoStream is Do for a response that is read as it arrives, such as a stream of
// server-sent events: it retries as Do does, on failures and on the retried
// statuses, and returns the first response it does not retry with its body
// unread. The caller reads and closes it. Once a response is returned
// nothing is retried: a failure while its body is read is the caller's to
// report.
func DoStream(ctx context.Context, client *http.Client, newRequest func() (*http.Request, error), policy RetryPolicy,
	onRetry func(attempt int, backoff time.Duration, cause error)) (*http.Response, error) {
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
		response, err := client.Do(req)
		retryable := err != nil || slices.Contains(policy.RetryOn, response.StatusCode)
		if !retryable || attempt > policy.MaxRetries || ctx.Err() != nil {
			return response, err
		}
		cause := err
		var header http.Header
		if cause == nil {
			cause = fmt.Errorf("retryable status code: %d", response.StatusCode)
			header = response.Header
		}
		if !pause(ctx, attempt, backoff, maxBackoff, header, cause, onRetry) {
			return response, nil
		}
		// The answer of a retried attempt is not read.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
		response.Body.Close()
		backoff = min(backoff*2, maxBackoff)
	}
}

// pause waits before the next attempt of a call: the backoff, or longer when
// the retried response says when to try again (Retry-After, on a 429 or a
// 503), within maxBackoff. It returns false, without waiting, when that wait
// would end after the deadline of ctx: the answer the service gave is then
// the result. header is that of the retried response; nil after a failure
// without one.
func pause(ctx context.Context, attempt int, backoff, maxBackoff time.Duration, header http.Header, cause error,
	onRetry func(attempt int, backoff time.Duration, cause error)) bool {
	wait := backoff
	if header != nil {
		if after, ok := retryAfter(header, time.Now()); ok {
			wait = min(max(wait, after), maxBackoff)
			if deadline, ok := ctx.Deadline(); ok && time.Now().Add(wait).After(deadline) {
				return false
			}
		}
	}
	if onRetry != nil {
		onRetry(attempt, wait, cause)
	}
	select {
	case <-time.After(wait):
	case <-ctx.Done():
	}
	return true
}

// retryAfter reads the Retry-After header of a response: a number of
// seconds, or an HTTP date. ok is false when there is none, or it cannot be
// read.
func retryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	if when, err := http.ParseTime(value); err == nil {
		return max(when.Sub(now), 0), true
	}
	return 0, false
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
