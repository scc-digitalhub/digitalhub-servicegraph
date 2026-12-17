// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// errSilent is the cause of the end of an attempt whose service sent nothing
// for the node's timeout.
var errSilent = errors.New("the service sent nothing for the timeout")

// idleReader resets timer whenever some of the answer arrives: the timeout
// bounds the silence between two pieces, not the whole answer.
type idleReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	return n, err
}

// sendStream sends a request that asks for a streamed answer, and returns
// the document assembled from the stream as the body of the response.
//
//   - The timeout of the node bounds the wait for the response and then the
//     silence between two pieces; the deadline of the event bounds the whole.
//   - Retries are those of the node, until a response is received. A stream
//     that breaks once it has begun is not retried: 502.
//   - A response that is not a stream (an error, or a server that ignored
//     the request for one) is read as it is.
func (n *node) sendStream(ctx context.Context, span trace.Span, body []byte, headers map[string]string,
	policy resilience.RetryPolicy, onRetry func(int, time.Duration, error)) (*resilience.Response, error) {
	timeout := time.Duration(n.conf.Timeout) * time.Second
	var (
		attempt context.Context
		cancel  context.CancelCauseFunc
		silence *time.Timer
		sent    time.Time
	)
	stop := func() {
		if silence != nil {
			silence.Stop()
		}
		if cancel != nil {
			cancel(nil)
		}
	}
	defer stop()
	newRequest := func() (*http.Request, error) {
		stop()
		attempt, cancel = context.WithCancelCause(ctx)
		end := cancel
		silence = time.AfterFunc(timeout, func() { end(errSilent) })
		sent = time.Now()
		req, err := http.NewRequestWithContext(attempt, http.MethodPost, n.conf.endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		req.Header.Set("Accept", "text/event-stream")
		return req, nil
	}
	resp, err := resilience.DoStream(ctx, n.streamClient, newRequest, policy, onRetry)
	if err != nil {
		return nil, n.streamFailure(err, attempt, -1)
	}
	defer resp.Body.Close()
	reader := &idleReader{r: resp.Body, timer: silence, timeout: timeout}

	if resp.StatusCode >= 300 || payload.MediaType(resp.Header.Get("Content-Type")) != "text/event-stream" {
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, n.streamFailure(err, attempt, -1)
		}
		return &resilience.Response{StatusCode: resp.StatusCode, Header: resp.Header, Body: data}, nil
	}

	assembled := newAssembler(n.conf.Operation == "chat", func() {
		elapsed := time.Since(sent)
		n.tokens.FirstToken(elapsed)
		span.AddEvent("first token", trace.WithAttributes(attribute.Float64("seconds", elapsed.Seconds())))
	})
	if err := readEvents(reader, assembled.add); err != nil {
		return nil, n.streamFailure(err, attempt, assembled.pieces)
	}
	document, err := assembled.document()
	if err != nil {
		return nil, badAnswer("the stream cannot be assembled: %v", err)
	}
	header := resp.Header.Clone()
	header.Set("Content-Type", payload.ContentTypeJSON)
	return &resilience.Response{StatusCode: resp.StatusCode, Header: header, Body: document}, nil
}

// streamFailure returns the failure of a streamed call with the status of
// its error event: 504 when the service was silent for the timeout, or the
// deadline of the event passed; 499 when the caller went away; 502 for a
// stream that was cut short, broke, or reported an error, and for a service
// that could not be reached. pieces is the number of pieces received, -1
// before the stream began.
func (n *node) streamFailure(err error, attempt context.Context, pieces int) error {
	var reported *streamError
	switch {
	case attempt != nil && errors.Is(context.Cause(attempt), errSilent):
		return &statusError{status: http.StatusGatewayTimeout,
			err: fmt.Errorf("the service sent no part of the answer for %d s (timeout)", n.conf.Timeout)}
	case errors.As(err, &reported):
		return &statusError{status: http.StatusBadGateway, err: reported}
	case errors.Is(err, errStreamCut):
		return &statusError{status: http.StatusBadGateway,
			err: fmt.Errorf("the stream was cut short after %d pieces, before its end", pieces)}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return &statusError{status: transportErrorStatus(err), err: err}
	case pieces >= 0:
		return &statusError{status: http.StatusBadGateway, err: fmt.Errorf("the stream broke after %d pieces: %w", pieces, err)}
	}
	return &statusError{status: transportErrorStatus(err), err: err}
}
