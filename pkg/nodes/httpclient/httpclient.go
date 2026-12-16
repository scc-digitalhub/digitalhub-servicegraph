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
	"strings"
	"sync"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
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
	httpClient *http.Client
	// name identifies the node in errors and logs; breaker and metrics are
	// shared by all the flows of the node (nil when the flow was created
	// outside a graph).
	name    string
	breaker *resilience.Breaker
	metrics *metrics.Node
	logger  *slog.Logger
}

// Verify HttpClient satisfies the Flow interface.
var _ streams.Flow = (*HttpClient)(nil)

// NewHttpClient returns a new HttpClient operator with an HTTP client of its
// own. Inside a graph, flows are created through the node's Factory instead,
// so that all flows of a node share one connection pool.
func NewHttpClient(conf Configuration) *HttpClient {
	client, _ := createClient(conf.Timeout)
	return newHttpClient(conf, client, nil, nil, "")
}

// newHttpClient returns a running HttpClient flow that sends its requests
// through the given client.
func newHttpClient(conf Configuration, client *http.Client, breaker *resilience.Breaker, m *metrics.Node, name string) *HttpClient {
	if name == "" {
		name = conf.URL
	}
	hcFlow := &HttpClient{
		conf:       conf,
		in:         make(chan any),
		out:        make(chan any),
		httpClient: client,
		name:       name,
		breaker:    breaker,
		metrics:    m,
		logger: slog.Default().With(
			slog.Group("node",
				slog.String("type", "http"),
				slog.String("name", name),
				slog.String("url", conf.URL),
			)),
	}

	// start processing stream elements
	go hcFlow.stream()

	return hcFlow
}

// factory creates the flows of one HTTP node. All of them send their requests
// through the same client, so connections to the service are kept alive and
// reused across requests instead of being opened for every flow.
type factory struct {
	conf      *Configuration
	client    *http.Client
	transport *http.Transport
	name      string
	breaker   *resilience.Breaker
	metrics   *metrics.Node
}

func (f *factory) NewFlow(ctx context.Context) (streams.Flow, error) {
	return newHttpClient(*f.conf, f.client, f.breaker, f.metrics, f.name), nil
}

func (f *factory) Close() error {
	f.transport.CloseIdleConnections()
	return nil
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
			for element := range hc.in {
				// Pass error events through without making an HTTP call.
				if ev, ok := element.(streams.Event); ok && ev.GetStatus() >= 400 {
					hc.logger.Debug("Passing through error event", slog.Int("status", ev.GetStatus()))
					hc.out <- element
					continue
				}
				ctx := streams.ExtractContext(element)
				hc.out <- hc.process(streams.NewEventFrom(ctx, element))
			}
		}()
	}

	// wait for worker goroutines to finish processing inbound elements
	wg.Wait()
	// close the output channel
	close(hc.out)
}

// process handles one event: it consults the circuit breaker, calls the
// service, and records the outcome in the breaker and the metrics. It always
// returns an event - an unexpected panic becomes an error event for this
// event, and the worker carries on with the next one.
func (hc *HttpClient) process(msg streams.Event) (result streams.Event) {
	// An event whose deadline has already passed (it waited too long
	// upstream) is not sent: the answer could not be used, and the failure
	// would be blamed on the service.
	if ctx := msg.GetContext(); ctx != nil && ctx.Err() != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", hc.name, ctx.Err()), transportErrorStatus(ctx.Err()))
	}
	ticket, allowed := hc.breaker.Allow()
	if !allowed {
		hc.metrics.BreakerRejected()
		return streams.NewErrorEventFrom(msg,
			fmt.Errorf("node %q: %w", hc.name, resilience.ErrOpen), http.StatusServiceUnavailable)
	}
	end := hc.metrics.Begin()
	started := time.Now()
	serviceFailed := false
	defer func() {
		if r := recover(); r != nil {
			hc.logger.Error("Panic while processing an event", slog.Any("panic", r))
			result = streams.NewErrorEventFrom(msg, fmt.Errorf("node %q failed unexpectedly: %v", hc.name, r),
				http.StatusInternalServerError)
			hc.breaker.Abandon(ticket)
			end(false)
			return
		}
		hc.breaker.RecordOutcome(resilience.Call{
			Ticket:         ticket,
			Ctx:            msg.GetContext(),
			Started:        started,
			BudgetStart:    streams.BudgetStart(msg.GetContext(), msg),
			AttemptTimeout: time.Duration(hc.conf.Timeout) * time.Second,
		}, serviceFailed)
		end(!streams.IsError(result))
	}()
	result, serviceFailed = hc.call(msg)
	return result
}

// call sends the event to the service. serviceFailed reports whether the
// failure, if any, is the service's (unreachable, timed out, status >= 500)
// rather than the request's.
func (hc *HttpClient) call(msg streams.Event) (result streams.Event, serviceFailed bool) {
	rootContext := msg.GetContext()
	if rootContext == nil {
		rootContext = context.Background()
	}

	// create span for http client call
	tr := otel.Tracer("servicegraph/node/http")
	childCtx, span := tr.Start(rootContext, "HTTP Client Node")
	defer span.End()

	// The request body: the result of the input expression, of the input
	// template, or the body of the event as it is. With an expression the
	// body of the event is read only if the expression uses it.
	var requestBody []byte
	var contentType string
	var err error
	switch {
	case hc.conf.inExpr != nil:
		requestBody, contentType, err = hc.conf.inExpr.EvalEvent(msg)
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: input_expr: %w", hc.name, err), expr.Status(err)), false
		}
		if contentType == "" {
			// Bytes do not say what they are: an image says it in its
			// header; anything else is sent as bytes. (The content type of
			// the incoming event, often JSON, would be wrong.)
			contentType = payload.ContentTypeOctetStream
			if image, err := payload.ImageContentType(requestBody); err == nil {
				contentType = image
			}
		}
	default:
		if body := msg.GetBody(); body != nil {
			requestBody, err = util.ConvertBody(body, hc.conf.inTemplateObj)
			if err != nil {
				return streams.NewErrorEventFrom(msg, err, 500), false
			}
		}
	}

	// enrich message via grounding function
	req, err := hc.conf.ground(msg, requestBody)
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, 500), false
	}
	requestHeaders := req.GetHeaders()
	// The expression decides what the body is, unless the node's
	// configuration says otherwise.
	if contentType != "" && !util.HasHeader(hc.conf.Headers, "Content-Type") {
		util.SetHeader(requestHeaders, "Content-Type", contentType)
	}
	if requestBody != nil {
		// add request body to span
		util.AddRequestToSpan(childCtx, requestBody, util.GetHeader(requestHeaders, "Content-Type"))
	}

	retryOn := hc.conf.RetryOn
	if retryOn == nil {
		retryOn = defaultRetryOn
	}
	policy := resilience.RetryPolicy{
		MaxRetries: hc.conf.MaxRetries,
		Backoff:    time.Duration(hc.conf.RetryBackoffMs) * time.Millisecond,
		MaxBackoff: 10 * time.Second,
		RetryOn:    retryOn,
	}
	// A fresh request for each attempt (bodies cannot be replayed).
	newRequest := func() (*http.Request, error) {
		var body io.Reader
		if requestBody != nil {
			body = bytes.NewReader(requestBody)
		}
		httpReq, err := http.NewRequestWithContext(rootContext, strings.ToUpper(req.GetMethod()), req.GetURL(), body)
		if err != nil {
			return nil, err
		}
		for header, value := range requestHeaders {
			httpReq.Header.Set(header, value)
		}
		return httpReq, nil
	}
	resp, lastErr := resilience.Do(rootContext, hc.httpClient, newRequest, policy,
		func(attempt int, backoff time.Duration, cause error) {
			hc.logger.Warn("HTTP call failed, retrying",
				slog.String("url", req.GetURL()),
				slog.Int("attempt", attempt),
				slog.Duration("backoff", backoff),
				slog.Any("error", cause))
		})
	if lastErr != nil {
		// No response from the upstream service: report it the way a gateway
		// does (504 on timeout, 502 otherwise).
		return streams.NewErrorEventFrom(msg, lastErr, transportErrorStatus(lastErr)), true
	}

	headers := make(map[string]string)
	for key, values := range resp.Header {
		headers[key] = strings.Join(values, ", ")
	}
	// The body may be rewritten by the output expression or template (and is
	// fully buffered either way), so the upstream framing headers no longer
	// apply.
	delete(headers, "Content-Length")
	delete(headers, "Transfer-Encoding")

	body := resp.Body
	// part is the result of the output expression when it is a typed part
	// (an image, a tensor): it is passed on as it is, not serialized.
	var part streams.Part
	// The output expression or template describes the shape of a successful
	// response; error responses are passed on untouched so the upstream
	// status and error payload reach the caller / error sink.
	switch {
	case resp.StatusCode >= 400:
	case hc.conf.outExpr != nil:
		// The expression sees the response as an event of this flow: the
		// service's body, headers and status, and the origin of msg.
		response, err := streams.Derive(msg).WithBody(resp.Body).WithHeaders(headers).WithStatus(resp.StatusCode).Build()
		if err != nil {
			return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError), false
		}
		result, err := hc.conf.outExpr.EvalResult(response.GetContext(), expr.EventVars(response))
		if err != nil {
			return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: output_expr: %w", hc.name, err), expr.Status(err)), false
		}
		contentType := result.ContentType
		body = result.Body
		if result.Part != nil {
			part = result.Part
			contentType = part.ContentType()
		}
		if contentType != "" {
			util.SetHeader(headers, "Content-Type", contentType)
		}
	default:
		body, err = util.ConvertBody(resp.Body, hc.conf.outTemplateObj)
		if err != nil {
			return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError), false
		}
	}

	// The result continues the processing of msg: same ID and origin.
	builder := streams.Derive(msg)
	if part != nil {
		builder.WithMainPart(part)
	} else {
		builder.WithBody(body)
	}
	built, err := builder.
		WithURL(req.GetURL()).
		WithMethod(req.GetMethod()).
		WithHeaders(headers).
		WithStatus(resp.StatusCode).
		Build()
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, http.StatusInternalServerError), false
	}

	if util.TraceBodiesEnabled() {
		// Only then: the body of a typed part is serialized to be recorded.
		util.AddResponseToSpan(childCtx, built.GetBody(), built.GetContentType())
	}

	return built, resp.StatusCode >= 500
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

// createClient returns the HTTP client of a node together with its transport
// (which is wrapped for tracing inside the client, so it is returned
// separately to let the owner close idle connections).
//
// timeoutSeconds bounds one attempt: sending the request and reading the
// whole response.
func createClient(timeoutSeconds int) (*http.Client, *http.Transport) {
	if timeoutSeconds <= 0 {
		timeoutSeconds = defaultTimeout
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          256,              // Maximum idle connections
		MaxIdleConnsPerHost:   64,               // Idle connections kept per service; more are closed after use
		IdleConnTimeout:       90 * time.Second, // Idle connection timeout
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    false, // Enable compression
		DisableKeepAlives:     false, // Enable keep-alives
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
	}, transport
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

// NewFactory implements nodes.FactoryProvider: the node's configuration is
// parsed and its HTTP client created once, at start-up.
func (c *HTTPProcessor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	client, transport := createClient(conf.Timeout)
	name := spec.NodeName
	if name == "" {
		name = conf.URL
	}
	m := metrics.ForNode(name, "http")
	logger := slog.Default().With(slog.Group("node", slog.String("type", "http"), slog.String("name", name)))
	breaker := resilience.NewBreaker(conf.CircuitBreaker, func(state resilience.State) {
		m.BreakerState(int(state))
		logger.Warn("Circuit breaker changed state", slog.String("state", state.String()))
	})
	if breaker != nil {
		// A new breaker is closed. The metric is process-wide, and would
		// otherwise keep the state of an earlier run of the same node.
		m.BreakerState(int(resilience.Closed))
	}
	return &factory{conf: conf, client: client, transport: transport, name: name, breaker: breaker, metrics: m}, nil
}

func (c *HTTPProcessor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
