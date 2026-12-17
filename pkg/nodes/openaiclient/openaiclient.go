// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package openaiclient implements the "openai" node: a call to a service
// that speaks the OpenAI API (chat completion, embeddings, ...), served by
// vLLM, KubeAI, Ollama, llama.cpp or a hosted provider.
//
// The node builds the request of its operation from the event: messages are
// written as text and expressions, and the images and audio an expression
// gives are sent in the form the API has for them. It reads the answer as the
// whole document, as its text, or as the JSON in its text.
package openaiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/metrics"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/flow"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Kind is the node kind under which the node is registered.
const Kind = "openai"

// node calls the service for the events of one node of the graph. It is
// shared by all the flows of the node.
type node struct {
	conf   *Configuration
	name   string
	client *http.Client
	// streamClient has no timeout of its own: a streamed answer is bounded
	// by the time between its pieces (see sendStream).
	streamClient *http.Client
	transport    *http.Transport
	breaker      *resilience.Breaker
	metrics      *metrics.Node
	tokens       *metrics.Tokens
	logger       *slog.Logger
	// limit is the budget of tokens per minute; nil without one.
	limit *tokenLimit
	// noUsage is told once that the service reports no usage, so that the
	// limit of tokens cannot work.
	noUsage sync.Once
}

func newNode(conf *Configuration, name string, m *metrics.Node, tokens *metrics.Tokens) *node {
	if name == "" {
		name = Kind
	}
	client, transport := createClient(conf.Timeout)
	logger := slog.Default().With(slog.Group("node", slog.String("type", Kind), slog.String("name", name)))
	n := &node{conf: conf, name: name, client: client, transport: transport, metrics: m, tokens: tokens, logger: logger,
		streamClient: &http.Client{Transport: client.Transport, CheckRedirect: sameHost}, limit: newTokenLimit(conf.MaxTokensPerMinute)}
	n.breaker = resilience.NewBreaker(conf.CircuitBreaker, func(state resilience.State) {
		m.BreakerState(int(state))
		logger.Warn("Circuit breaker changed state", slog.String("state", state.String()))
	})
	if n.breaker != nil {
		// The metric is process-wide, and would otherwise keep the state of
		// an earlier run of the same node.
		m.BreakerState(int(resilience.Closed))
	}
	return n
}

// createClient returns the HTTP client of a node and its transport. The
// timeout bounds one attempt: sending the request and reading the whole
// response. A redirect is followed only to the same scheme and host (see
// sameHost).
func createClient(timeoutSeconds int) (*http.Client, *http.Transport) {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
	}
	return &http.Client{
		Transport:     otelhttp.NewTransport(transport),
		Timeout:       time.Duration(timeoutSeconds) * time.Second,
		CheckRedirect: sameHost,
	}, transport
}

// sameHost is the redirect policy of the node: a redirect to another scheme
// or host is not followed, and its response is the answer (the node reports
// it as an error). Go's client drops Authorization on such a redirect, but
// it would send the other headers, an api-key header of Azure among them,
// and the body of the request (the prompt, the pictures) again.
func sameHost(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0].URL
	if req.URL.Scheme != first.Scheme || req.URL.Host != first.Host {
		return http.ErrUseLastResponse
	}
	return nil
}

// newFlow returns a running flow that calls the service for the events it
// receives.
func (n *node) newFlow() streams.Flow {
	return flow.NewFlatMap(func(element any) []any {
		// Error events go around the node.
		if streams.IsError(element) {
			return []any{element}
		}
		return []any{n.process(streams.NewEventFrom(streams.ExtractContext(element), element))}
	}, n.conf.NumInstances)
}

// process handles one event: it consults the circuit breaker, calls the
// service, and records the outcome. It always returns an event: a panic
// becomes an error event for this event.
func (n *node) process(msg streams.Event) (result streams.Event) {
	// An event whose deadline has passed is not sent: the answer could not
	// be used, and the failure would be blamed on the service.
	if ctx := msg.GetContext(); ctx != nil && ctx.Err() != nil {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", n.name, ctx.Err()), transportErrorStatus(ctx.Err()))
	}
	if wait, ok := n.limit.allow(); !ok {
		n.tokens.Limited()
		return n.refuse(msg, wait)
	}
	ticket, allowed := n.breaker.Allow()
	if !allowed {
		n.metrics.BreakerRejected()
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", n.name, resilience.ErrOpen), http.StatusServiceUnavailable)
	}
	end := n.metrics.Begin()
	started := time.Now()
	serviceFailed := false
	called := false
	defer func() {
		if r := recover(); r != nil {
			n.logger.Error("Panic while processing an event", slog.Any("panic", r))
			result = streams.NewErrorEventFrom(msg, fmt.Errorf("node %q failed unexpectedly: %v", n.name, r), http.StatusInternalServerError)
			n.breaker.Abandon(ticket)
			end(false)
			return
		}
		if !called {
			// The request could not be built: the service was not called,
			// so its health is unknown.
			n.breaker.Abandon(ticket)
		} else {
			n.breaker.RecordOutcome(resilience.Call{
				Ticket:         ticket,
				Ctx:            msg.GetContext(),
				Started:        started,
				BudgetStart:    streams.BudgetStart(msg.GetContext(), msg),
				AttemptTimeout: time.Duration(n.conf.Timeout) * time.Second,
			}, serviceFailed)
		}
		end(!streams.IsError(result))
	}()
	result, called, serviceFailed = n.call(msg)
	return result
}

// call builds the request for msg, sends it and reads the response. called
// reports whether the service was called; serviceFailed whether the failure,
// if any, is the service's (unreachable, timed out, status >= 500).
func (n *node) call(msg streams.Event) (result streams.Event, called, serviceFailed bool) {
	ctx := msg.GetContext()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, span := otel.Tracer("servicegraph/node/openai").Start(ctx, "OpenAI Node",
		trace.WithAttributes(attribute.String("gen_ai.operation.name", n.conf.op.span)))
	defer span.End()
	fail := func(err error) streams.Event {
		return streams.NewErrorEventFrom(msg, fmt.Errorf("node %q: %w", n.name, err), statusOf(err))
	}

	body, contentType, request, err := n.conf.buildRequest(ctx, msg)
	if err != nil {
		return fail(err), false, false
	}
	if model, ok := request["model"].(string); ok {
		span.SetAttributes(attribute.String("gen_ai.request.model", model))
	}
	if !n.conf.op.form {
		// A form holds a file: it is not text to record.
		util.AddRequestToSpan(ctx, body, contentType)
	}
	headers := n.requestHeaders(msg, contentType)

	resp, err := n.send(ctx, span, body, headers)
	if err != nil {
		// No answer, or a stream that broke: reported as a gateway does
		// (see sendError). The message names the URL, never the key; it is
		// redacted all the same.
		return streams.NewErrorEventFrom(msg,
			fmt.Errorf("node %q: %s", n.name, redact(err.Error(), n.conf.APIKey)), statusOf(err)), true, true
	}

	responseHeaders := make(map[string]string, len(resp.Header))
	for name, values := range resp.Header {
		responseHeaders[name] = strings.Join(values, ", ")
	}
	delete(responseHeaders, "Content-Length")
	delete(responseHeaders, "Transfer-Encoding")

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		// A 3xx the client did not follow: a redirect to another host (see
		// sameHost), or one Go does not follow (300, 304, no Location).
		return fail(n.unfollowed(resp.StatusCode, util.GetHeader(responseHeaders, "Location"))), true, false
	}
	if resp.StatusCode >= 400 {
		// The error of the service, as it gave it: the error object of the
		// API reaches the caller unchanged.
		built, err := streams.Derive(msg).WithBody(resp.Body).WithHeaders(responseHeaders).
			WithURL(n.conf.endpoint).WithMethod(http.MethodPost).WithStatus(resp.StatusCode).Build()
		if err != nil {
			return fail(err), true, false
		}
		return built, true, resp.StatusCode >= 500
	}

	a, err := n.conf.op.read(resp.Body, util.GetHeader(responseHeaders, "Content-Type"))
	if err != nil {
		return fail(err), true, false
	}
	n.record(span, a)
	out, err := n.output(msg, resp.Body, responseHeaders, resp.StatusCode, a)
	if err != nil {
		return fail(err), true, false
	}
	built, err := n.resultEvent(msg, out, responseHeaders, resp.StatusCode, a)
	if err != nil {
		return fail(err), true, false
	}
	if util.TraceBodiesEnabled() && out.part == nil && n.conf.op.reply != replyAudio {
		util.AddResponseToSpan(ctx, out.body, out.contentType)
	}
	return built, true, false
}

// send sends the request, with the retries of the node, and returns the
// response with its body read. With stream, the body is the document
// assembled from the stream (see sendStream). An error has the status of
// its error event (see statusOf).
func (n *node) send(ctx context.Context, span trace.Span, body []byte, headers map[string]string) (*resilience.Response, error) {
	policy := resilience.RetryPolicy{
		MaxRetries: n.conf.MaxRetries,
		Backoff:    time.Duration(n.conf.RetryBackoffMs) * time.Millisecond,
		MaxBackoff: 10 * time.Second,
		RetryOn:    n.conf.RetryOn,
	}
	onRetry := func(attempt int, wait time.Duration, cause error) {
		n.logger.Warn("Call failed, retrying",
			slog.String("url", n.conf.endpoint), slog.Int("attempt", attempt),
			slog.Duration("backoff", wait), slog.String("error", redact(cause.Error(), n.conf.APIKey)))
	}
	if n.conf.Stream {
		return n.sendStream(ctx, span, body, headers, policy, onRetry)
	}
	newRequest := func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.conf.endpoint, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		return req, nil
	}
	resp, err := resilience.Do(ctx, n.client, newRequest, policy, onRetry)
	if err != nil {
		return nil, &statusError{status: transportErrorStatus(err), err: err}
	}
	return resp, nil
}

// requestHeaders returns the headers of the request for msg, in increasing
// order of precedence: the headers of the original request that
// forward_headers selects (none by default), the content type, the event
// ID, the key, and the configured headers.
func (n *node) requestHeaders(msg streams.Event, contentType string) map[string]string {
	originHeaders := msg.GetHeaders()
	if origin := msg.GetOrigin(); origin != nil {
		originHeaders = origin.Headers
	}
	headers := n.conf.forwarding.Select(originHeaders)
	util.SetHeader(headers, "Content-Type", contentType)
	if n.conf.op.reply == replyJSON {
		util.SetHeader(headers, "Accept", payload.ContentTypeJSON)
	}
	if id := msg.GetID(); id != "" {
		util.SetHeader(headers, streams.EventIDHeader, string(id))
	}
	if n.conf.APIKey != "" {
		util.SetHeader(headers, "Authorization", "Bearer "+n.conf.APIKey)
	}
	for name, value := range n.conf.Headers {
		util.SetHeader(headers, name, value)
	}
	return headers
}

// record counts the tokens of an answer and adds what it says to the span.
func (n *node) record(span trace.Span, a *answer) {
	n.tokens.Add(a.inputTokens, a.outputTokens)
	if n.limit != nil {
		if a.inputTokens < 0 && a.outputTokens < 0 {
			n.noUsage.Do(func() {
				n.logger.Warn("The service reports no usage: max_tokens_per_minute cannot count its tokens")
			})
		}
		n.limit.add(max(a.inputTokens, 0) + max(a.outputTokens, 0))
	}
	if a.model != "" {
		span.SetAttributes(attribute.String("gen_ai.response.model", a.model))
	}
	if a.finishReason != "" {
		span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{a.finishReason}))
	}
	if a.inputTokens >= 0 {
		span.SetAttributes(attribute.Int64("gen_ai.usage.input_tokens", a.inputTokens))
	}
	if a.outputTokens >= 0 {
		span.SetAttributes(attribute.Int64("gen_ai.usage.output_tokens", a.outputTokens))
	}
}

// resultEvent builds the resulting event: the result as its content, or,
// with output_part, as a named part next to the unchanged content of msg.
// It continues the processing of msg: same ID, origin and named parts.
func (n *node) resultEvent(msg streams.Event, out result, responseHeaders map[string]string, status int, a *answer) (streams.Event, error) {
	builder := streams.Derive(msg)
	var headers map[string]string
	if n.conf.OutputPart != "" {
		part := out.part
		if part == nil {
			part = payload.NewRaw(out.body, out.contentType)
		}
		builder.AddPart(n.conf.OutputPart, part)
		if main := streams.MainPart(msg); main != nil {
			builder.WithMainPart(main)
		} else {
			builder.WithBody(msg.GetBody())
		}
		// The content is that of msg, and so are the headers that describe
		// it.
		headers = make(map[string]string, len(msg.GetHeaders())+4)
		for name, value := range msg.GetHeaders() {
			headers[name] = value
		}
		status = msg.GetStatus()
		builder.WithURL(msg.GetURL()).WithMethod(msg.GetMethod()).WithFields(msg.GetFields())
	} else {
		if out.part != nil {
			builder.WithMainPart(out.part)
		} else {
			builder.WithBody(out.body)
		}
		headers = responseHeaders
		if out.contentType != "" {
			util.SetHeader(headers, "Content-Type", out.contentType)
		}
		builder.WithURL(n.conf.endpoint).WithMethod(http.MethodPost)
	}
	a.headers(headers)
	return builder.WithHeaders(headers).WithStatus(status).Build()
}

// unfollowed is the failure of an answer with a 3xx status that was not
// followed: 502, naming where it pointed when that is another host.
func (n *node) unfollowed(status int, location string) error {
	if location != "" {
		if base, err := url.Parse(n.conf.endpoint); err == nil {
			if target, err := base.Parse(location); err == nil && (target.Scheme != base.Scheme || target.Host != base.Host) {
				return badAnswer("the service redirected the request to %s, another host: not followed (set base_url to the address that answers)", target)
			}
		}
	}
	return badAnswer("the service answered with status %d, a redirect that was not followed (location: %s)", status, orUnknown(location))
}

// refuse answers an event the limit of tokens does not let through: 429,
// with the time to wait in Retry-After, which the HTTP source passes on to
// its caller, and a body in the error format of the API, which an OpenAI
// client behind the graph reads.
func (n *node) refuse(msg streams.Event, wait time.Duration) streams.Event {
	seconds := int64(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	body, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": fmt.Sprintf("node %q: the limit of %d tokens per minute is reached; try again in %d s",
			n.name, n.conf.MaxTokensPerMinute, seconds),
		"type":  "rate_limit_exceeded",
		"param": nil,
		"code":  "rate_limit_exceeded",
	}})
	refused, err := streams.Derive(msg).WithBody(body).
		WithHeaders(map[string]string{"Content-Type": payload.ContentTypeJSON, "Retry-After": strconv.FormatInt(seconds, 10)}).
		WithStatus(http.StatusTooManyRequests).Build()
	if err != nil {
		return streams.NewErrorEventFrom(msg, err, http.StatusTooManyRequests)
	}
	return refused
}

// minRedactedKey is the length below which a key is not looked for in a
// text: a key of a few characters (a test value) would match ordinary words.
const minRedactedKey = 8

// redact removes the key from a text, should it appear in it.
func redact(text, key string) string {
	if len(key) < minRedactedKey {
		return text
	}
	return strings.ReplaceAll(text, key, "[api key]")
}

// transportErrorStatus maps a failed round trip (no response received) to the
// status a gateway reports: 504 for timeouts, 502 for everything else.
func transportErrorStatus(err error) int {
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return 499
	}
	return http.StatusBadGateway
}

// factory creates the flows of one node; they share its client, breaker and
// metrics.
type factory struct {
	node *node
}

func (f *factory) NewFlow(context.Context) (streams.Flow, error) {
	return f.node.newFlow(), nil
}

func (f *factory) Close() error {
	f.node.transport.CloseIdleConnections()
	return nil
}

func init() {
	nodes.RegistrySingleton.Register(Kind, &Processor{})
}

// Processor is the node plugin of the openai node.
type Processor struct {
	nodes.Converter
	nodes.Validator
}

// Convert builds a flow with a client of its own. Inside a graph, flows are
// created through the factory instead.
func (p *Processor) Convert(spec *model.NodeConfig) (streams.Flow, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	return newNode(conf, spec.NodeName, nil, nil).newFlow(), nil
}

// NewFactory implements nodes.FactoryProvider: the configuration is parsed,
// its expressions compiled and the client created once, at start-up.
func (p *Processor) NewFactory(spec *model.NodeConfig) (nodes.Factory, error) {
	conf, err := parseConfiguration(spec.Spec)
	if err != nil {
		return nil, err
	}
	name := spec.NodeName
	if name == "" {
		name = Kind
	}
	return &factory{node: newNode(conf, name, metrics.ForNode(name, Kind), metrics.ForTokens(name))}, nil
}

func (p *Processor) Validate(spec *model.NodeConfig) error {
	_, err := parseConfiguration(spec.Spec)
	return err
}
