// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
)

// Http client takes one element calls the http api and produces.
//
// in  -- 1 -- 2 ---- 3 -- 4 ------ 5 --
//
// [ ---------- HTTP CALL ---------- ]
//
// out  -- 1 -- 2 ---- 3 -- 4 ------ 5 --
type HttpClient struct {
	conf       Configuration
	in         chan any
	out        chan any
	httpClient http.Client
	logger     *slog.Logger
}

// Verify HttpClient satisfies the Flow interface.
var _ streams.Flow = (*HttpClient)(nil)

// NewHttpClient returns a new HttpClient operator.
// T specifies the incoming element type, and the outgoing element type is R.
//
// mapFunction is the Map transformation function.
// parallelism specifies the number of goroutines to use for parallel processing. If
// the order of elements in the output stream must be preserved, set parallelism to 1.
//
// NewMap will panic if parallelism is less than 1.
func NewHttpClient(conf Configuration) *HttpClient {
	hcFlow := &HttpClient{
		conf:       conf,
		in:         make(chan any),
		out:        make(chan any),
		httpClient: *createClient(),
		logger: slog.Default().With(
			slog.Group("node",
				slog.String("type", "http"),
				slog.String("url", conf.URL),
			)),
	}

	// start processing stream elements
	go hcFlow.stream()

	return hcFlow
}

// Via asynchronously streams data to the given Flow and returns it.
func (hc *HttpClient) Via(flow streams.Flow) streams.Flow {
	go hc.transmit(flow)
	return flow
}

// To streams data to the given Sink and blocks until the Sink has completed
// processing all data.
func (hc *HttpClient) To(sink streams.Sink) {
	hc.transmit(sink)
	sink.AwaitCompletion()
}

// Out returns the output channel of the HttpClient operator.
func (m *HttpClient) Out() <-chan any {
	return m.out
}

// In returns the input channel of the HttpClient operator.
func (hc *HttpClient) In() chan<- any {
	return hc.in
}

func (hc *HttpClient) transmit(inlet streams.Inlet) {
	for element := range hc.Out() {
		inlet.In() <- element
	}
	close(inlet.In())
}

// stream reads elements from the input channel, applies the call
// to each element, and sends the resulting element to the output channel.
// It uses a pool of goroutines to process elements in parallel.
func (hc *HttpClient) stream() {
	var wg sync.WaitGroup
	// create a pool of worker goroutines
	for i := 0; i < hc.conf.NumInstances; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					hc.logger.Error("Worker panic recovered", slog.Any("panic", r))
				}
			}()
			for element := range hc.in {
				// Pass error events through without making an HTTP call.
				if ev, ok := element.(streams.Event); ok && ev.GetStatus() >= 400 {
					hc.logger.Debug("Passing through error event", slog.Int("status", ev.GetStatus()))
					hc.out <- element
					continue
				}
				ctx := streams.ExtractContext(element)
				hc.out <- hc.call(streams.NewEventFrom(ctx, element))
			}
		}()
	}

	// wait for worker goroutines to finish processing inbound elements
	wg.Wait()
	// close the output channel
	close(hc.out)
}

func (hc *HttpClient) call(msg streams.Event) streams.Event {
	rootContext := msg.GetContext()
	if rootContext == nil {
		rootContext = context.Background()
	}

	// create span for http client call
	tr := otel.Tracer("example/client")
	childCtx, span := tr.Start(rootContext, "HTTP Client Node")
	defer span.End()

	// enrich message via grounding function
	req, err := hc.conf.Ground(msg)
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, 500)
	}

	// process request body template if specified
	var bodyReader *bytes.Reader = nil
	if req.GetBody() != nil {
		body, err := util.ConvertBody(req.GetBody(), hc.conf.inTemplateObj)
		if err != nil {
			return streams.NewErrorEventFrom(msg, err, 500)
		}
		bodyReader = bytes.NewReader(body)
		// add request body to span
		util.AddRequestToSpan(childCtx, body, req.GetContentType())
	}

	// Determine which status codes should be retried.
	retryOn := hc.conf.RetryOn
	if retryOn == nil {
		retryOn = defaultRetryOn
	}
	backoff := time.Duration(hc.conf.RetryBackoffMs) * time.Millisecond
	if backoff <= 0 {
		backoff = 100 * time.Millisecond
	}

	var resp *http.Response
	var resBody []byte
	var lastErr error
	for attempt := 1; attempt <= hc.conf.MaxRetries+1; attempt++ {
		if bodyReader != nil {
			// Reset body position so each attempt reads the full body.
			_, _ = bodyReader.Seek(0, io.SeekStart)
		}
		// Create a fresh request for each attempt (bodies cannot be replayed).
		var reqBody io.Reader
		if bodyReader != nil {
			reqBody = bodyReader
		}
		httpReq2, err2 := http.NewRequestWithContext(rootContext, strings.ToUpper(req.GetMethod()), req.GetURL(), reqBody)
		if err2 != nil {
			return streams.NewErrorEventFrom(msg, err2, http.StatusInternalServerError)
		}
		for header, value := range req.GetHeaders() {
			httpReq2.Header.Set(header, value)
		}
		resp, resBody, lastErr = hc.do(httpReq2)
		retryable := lastErr != nil || slices.Contains(retryOn, resp.StatusCode)
		if !retryable || attempt > hc.conf.MaxRetries || rootContext.Err() != nil {
			break
		}
		cause := lastErr
		if cause == nil {
			cause = fmt.Errorf("retryable status code: %d", resp.StatusCode)
		}
		hc.logger.Warn("HTTP call failed, retrying",
			slog.String("url", req.GetURL()),
			slog.Int("attempt", attempt),
			slog.Duration("backoff", backoff),
			slog.Any("error", cause))
		select {
		case <-time.After(backoff):
		case <-rootContext.Done():
		}
		backoff = min(backoff*2, 10*time.Second)
	}
	if lastErr != nil {
		// No response from the upstream service: report it the way a gateway
		// does (504 on timeout, 502 otherwise).
		return streams.NewErrorEventFrom(msg, lastErr, transportErrorStatus(lastErr))
	}

	body := resBody
	if resp.StatusCode < 400 {
		// The output template describes the shape of a successful response;
		// error responses are passed on untouched so the upstream status and
		// error payload reach the caller / error sink.
		body, err = util.ConvertBody(resBody, hc.conf.outTemplateObj)
		if err != nil {
			return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError)
		}
	}

	headers := make(map[string]string)
	for key, values := range resp.Header {
		headers[key] = strings.Join(values, ", ")
	}
	// The body may have been rewritten by the output template (and is fully
	// buffered either way), so the upstream framing headers no longer apply.
	delete(headers, "Content-Length")
	delete(headers, "Transfer-Encoding")

	// The result continues the processing of msg: same ID and origin.
	result, err := streams.Derive(msg).
		WithBody(body).
		WithURL(req.GetURL()).
		WithMethod(req.GetMethod()).
		WithHeaders(headers).
		WithStatus(resp.StatusCode).
		Build()
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError)
	}

	util.AddResponseToSpan(childCtx, result.GetBody(), result.GetContentType())

	return result
}

// do performs a single request attempt and reads the whole response body.
func (hc *HttpClient) do(req *http.Request) (*http.Response, []byte, error) {
	resp, err := hc.httpClient.Do(req)
	if err != nil {
		if resp != nil {
			resp.Body.Close()
		}
		return nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	return resp, body, nil
}

// transportErrorStatus maps a failed round trip (no response received) to the
// status a gateway reports: 504 for timeouts, 502 for everything else.
func transportErrorStatus(err error) int {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func createClient() *http.Client {
	transport := &http.Transport{
		MaxIdleConns:        100,              // Maximum idle connections
		MaxIdleConnsPerHost: 10,               // Maximum idle connections per host
		IdleConnTimeout:     90 * time.Second, // Idle connection timeout
		DisableCompression:  false,            // Enable compression
		DisableKeepAlives:   false,            // Enable keep-alives
	}

	return &http.Client{
		Transport: otelhttp.NewTransport(transport),
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			// Custom redirect handling
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}
}

func init() {
	nodes.RegistrySingleton.Register("http", &HTTPProcessor{})
}

type HTTPProcessor struct {
	nodes.Converter
	nodes.Validator
}

func (c *HTTPProcessor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
	var conf *Configuration
	if cached := spec.ConfigCache(); cached != nil {
		conf = (*cached).(*Configuration)
	} else {
		parsed, err := parseConfiguration(spec.Spec)
		if err != nil {
			return nil, err
		}
		conf = parsed
		spec.SetConfigCache(conf)
	}
	return NewHttpClient(*conf), nil
}

func (c *HTTPProcessor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
