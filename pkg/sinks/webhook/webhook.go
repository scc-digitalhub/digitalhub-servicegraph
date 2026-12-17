// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package webhook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	otelhttp "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

type WebHook struct {
	conf       Configuration
	in         chan any
	done       chan struct{}
	httpClient http.Client
	logger     *slog.Logger
}

// Verify WebHook satisfies the Output
//
//	interface.
var _ streams.Sink = (*WebHook)(nil)

// NewWebHook returns a new WebHook operator.
func NewWebHook(conf Configuration) *WebHook {
	if conf.Parallelism <= 0 {
		conf.Parallelism = defaultParallelism
	}
	wh := &WebHook{
		conf:       conf,
		in:         make(chan any),
		done:       make(chan struct{}),
		httpClient: *createClient(conf.Timeout),
		logger: slog.Default().With(slog.Group("connector",
			slog.String("name", "webhook"),
			slog.String("type", "sink"),
			slog.String("url", conf.URL))),
	}

	go wh.stream()

	return wh
}

// In returns the input channel of the WebHook connector.
func (wh *WebHook) In() chan<- any {
	return wh.in
}

// AwaitCompletion blocks until the WebHook has processed all received data.
func (wh *WebHook) AwaitCompletion() {
	<-wh.done
}

func createClient(timeoutSeconds int) *http.Client {
	if timeoutSeconds <= 0 {
		timeoutSeconds = defaultTimeout
	}
	transport := &http.Transport{
		MaxIdleConns:        100,              // Maximum idle connections
		MaxIdleConnsPerHost: 10,               // Maximum idle connections per host
		IdleConnTimeout:     90 * time.Second, // Idle connection timeout
		DisableCompression:  false,            // Enable compression
		DisableKeepAlives:   false,            // Enable keep-alives
	}

	return &http.Client{
		Transport: otelhttp.NewTransport(transport),
		Timeout:   time.Duration(timeoutSeconds) * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Custom redirect handling
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}
}

// stream reads elements from the input channel, applies the call
// to each element, and sends the resulting element to the output channel.
// It uses a pool of goroutines to process elements in parallel.
func (whc *WebHook) stream() {
	var wg sync.WaitGroup
	defer close(whc.done)
	// create a pool of worker goroutines
	for i := 0; i < whc.conf.Parallelism; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for element := range whc.in {
				ctx := streams.ExtractContext(element)
				if ctx == nil {
					ctx = context.Background()
				}
				// A sink has no downstream to report to: log failed deliveries.
				if result := whc.call(streams.NewEventFrom(ctx, element)); streams.IsError(result) {
					whc.logger.Warn("Webhook delivery failed",
						slog.Int("status", result.GetStatus()),
						slog.String("body", string(result.GetBody())))
				}
			}
		}()
	}

	// wait for worker goroutines to finish processing inbound elements
	wg.Wait()
}

func (whc *WebHook) call(msg streams.Event) streams.Event {
	defer util.FinalizeOTelSpans(msg.GetContext())

	ctx := msg.GetContext()
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := whc.conf.Ground(msg)
	if err != nil {
		return streams.NewErrorEvent(ctx, err, 500)
	}

	retryOn := whc.conf.RetryOn
	if retryOn == nil {
		retryOn = resilience.DefaultRetryOn
	}
	policy := resilience.RetryPolicy{
		MaxRetries: whc.conf.MaxRetries,
		Backoff:    time.Duration(whc.conf.RetryBackoffMs) * time.Millisecond,
		MaxBackoff: 10 * time.Second,
		RetryOn:    retryOn,
	}
	// A fresh request for each attempt (bodies cannot be replayed).
	newRequest := func() (*http.Request, error) {
		var body io.Reader
		if req.GetBody() != nil {
			body = bytes.NewReader(req.GetBody())
		}
		httpReq, err := http.NewRequestWithContext(ctx, strings.ToUpper(req.GetMethod()), req.GetURL(), body)
		if err != nil {
			return nil, err
		}
		for header, value := range req.GetHeaders() {
			httpReq.Header.Set(header, value)
		}
		return httpReq, nil
	}
	resp, err := resilience.Do(ctx, &whc.httpClient, newRequest, policy,
		func(attempt int, backoff time.Duration, cause error) {
			whc.logger.Warn("Webhook delivery failed, retrying",
				slog.Int("attempt", attempt),
				slog.Duration("backoff", backoff),
				slog.Any("error", cause))
		})
	if err != nil {
		// No response was received.
		return streams.NewErrorEvent(ctx, err, http.StatusBadGateway)
	}
	if resp.StatusCode >= 400 {
		result, _ := streams.NewGenericEvent(ctx, resp.Body, "", "", nil, nil, resp.StatusCode)
		return result
	}
	return streams.NewEventFrom(ctx, resp.Body)
}

func init() {
	sinks.RegistrySingleton.Register("webhook", &WebHookProcessor{})
}

type WebHookProcessor struct {
	sinks.Converter
	sinks.Validator
}

func (c *WebHookProcessor) Convert(output model.OutputSpec) (streams.Sink, error) {
	conf, err := parseConfiguration(output.Spec)
	if err != nil {
		return nil, err
	}
	return NewWebHook(*conf), nil
}

func (c *WebHookProcessor) Validate(spec model.OutputSpec) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
