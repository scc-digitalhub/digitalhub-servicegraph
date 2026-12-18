// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/template"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

const (
	defaultMethod  = "POST"
	defaultTimeout = 30 // seconds
)

type Configuration struct {
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	Params         map[string]string `json:"params,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	NumInstances   int               `json:"num_instances,omitempty"`
	InputTemplate  string            `json:"input_template,omitempty"`
	OutputTemplate string            `json:"output_template,omitempty"`
	// InputExpr is a CEL expression over the incoming event that produces
	// the request body; OutputExpr is one over the service's response that
	// produces the body of the resulting event (see package expr). Each is
	// an alternative to the corresponding template.
	InputExpr  string `json:"input_expr,omitempty"`
	OutputExpr string `json:"output_expr,omitempty"`
	// ForwardHeaders selects which headers of the original request are sent
	// to the service (see util.HeaderForwarding). Omitted: all. An empty
	// list: none. A list: exactly those names ("*" for all).
	ForwardHeaders *[]string `json:"forward_headers,omitempty"`
	// ForwardParams lists the query parameters of the original request that
	// are appended to the service URL ("*" for all). Unlike headers, nothing
	// is forwarded when it is not specified. Configured Params win over a
	// forwarded parameter of the same name.
	ForwardParams []string `json:"forward_params,omitempty"`
	// Timeout is the time allowed, in seconds, for one attempt: sending the
	// request and reading the whole response (default 30).
	Timeout int `json:"timeout,omitempty"`
	// CircuitBreaker, when set, stops calling a service that keeps failing
	// (see resilience.Breaker). A call counts as failed when the service
	// could not be reached, timed out, or answered with a status >= 500.
	CircuitBreaker *resilience.BreakerConfig `json:"circuit_breaker,omitempty"`
	// RetryOn is a list of HTTP status codes that trigger a retry.
	// Defaults to [500, 502, 503, 504] when nil.
	RetryOn []int `json:"retry_on,omitempty"`
	// MaxRetries is the number of retries on a failed or retryable response.
	// 0 = no retries.
	MaxRetries int `json:"max_retries,omitempty"`
	// RetryBackoffMs is the initial backoff in milliseconds between retries.
	// Doubles each attempt, capped at 10 s. Defaults to 100 ms.
	RetryBackoffMs int `json:"retry_backoff_ms,omitempty"`
	inTemplateObj  *template.Template
	outTemplateObj *template.Template
	inExpr         *expr.Program
	outExpr        *expr.Program
	// targetURL is URL with the configured Params appended as query parameters.
	targetURL string
	// forwarding is the compiled ForwardHeaders policy.
	forwarding util.HeaderForwarding
	// baseURL is the parsed URL, used to build per-event URLs when
	// ForwardParams is set.
	baseURL *url.URL
}

// forwardsParam reports whether the named query parameter of the original
// request is passed on to the service.
func (c *Configuration) forwardsParam(name string) bool {
	return slices.Contains(c.ForwardParams, "*") || slices.Contains(c.ForwardParams, name)
}

// targetFor returns the URL to call for an event with the given original
// query parameters.
func (c *Configuration) targetFor(originFields map[string]string) string {
	if c.baseURL == nil || len(c.ForwardParams) == 0 {
		// Nothing depends on the event: the URL was computed once.
		if c.targetURL != "" {
			return c.targetURL
		}
		return c.URL
	}
	target := *c.baseURL
	query := target.Query()
	for name, value := range originFields {
		if c.forwardsParam(name) {
			query.Set(name, value)
		}
	}
	for name, value := range c.Params {
		query.Set(name, value)
	}
	target.RawQuery = query.Encode()
	return target.String()
}

// defaultRetryOn lists the response status codes retried when RetryOn is unset.
var defaultRetryOn = resilience.DefaultRetryOn

// NewConfiguration returns a Configuration with defaults applied.
func NewConfiguration(url, method string, params, headers map[string]string, numInstances int) *Configuration {
	conf := &Configuration{
		URL:          url,
		Method:       method,
		Params:       params,
		Headers:      headers,
		NumInstances: numInstances,
	}
	// The constructor keeps its lenient historical behaviour: an invalid URL is
	// reported when the first request is built.
	_ = conf.applyDefaults()
	return conf
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), apply defaults, compile templates, validate.
// Both Validate and Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.URL == "" {
		return nil, errors.New("httpclient node requires a valid url")
	}
	// A negative value is refused before the defaults replace what is not
	// positive.
	if conf.NumInstances < 0 {
		return nil, errors.New("httpclient node requires a valid number of instances")
	}
	if conf.Timeout < 0 {
		return nil, errors.New("httpclient node requires a non-negative timeout")
	}
	if err := conf.applyDefaults(); err != nil {
		return nil, err
	}
	allowedMethods := []string{http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace}
	if !slices.Contains(allowedMethods, strings.ToUpper(conf.Method)) {
		return nil, errors.New("httpclient node requires a valid method")
	}
	if conf.MaxRetries < 0 {
		return nil, errors.New("httpclient node requires a non-negative max_retries")
	}
	if conf.RetryBackoffMs < 0 {
		return nil, errors.New("httpclient node requires a non-negative retry_backoff_ms")
	}
	if err := conf.CircuitBreaker.Validate(); err != nil {
		return nil, fmt.Errorf("httpclient node: %w", err)
	}
	if conf.InputTemplate != "" {
		tmpl, err := util.BuildTemplate(conf.InputTemplate, "inputTemplate")
		if err != nil {
			return nil, errors.New("httpclient node has invalid input_template: " + err.Error())
		}
		conf.inTemplateObj = tmpl
	}
	if conf.OutputTemplate != "" {
		tmpl, err := util.BuildTemplate(conf.OutputTemplate, "outputTemplate")
		if err != nil {
			return nil, errors.New("httpclient node has invalid output_template: " + err.Error())
		}
		conf.outTemplateObj = tmpl
	}
	if conf.InputExpr != "" {
		if conf.InputTemplate != "" {
			return nil, errors.New("httpclient node has both input_template and input_expr: set one")
		}
		program, err := expr.Compile(conf.InputExpr)
		if err != nil {
			return nil, fmt.Errorf("httpclient node has invalid input_expr: %w", err)
		}
		conf.inExpr = program
	}
	if conf.OutputExpr != "" {
		if conf.OutputTemplate != "" {
			return nil, errors.New("httpclient node has both output_template and output_expr: set one")
		}
		program, err := expr.Compile(conf.OutputExpr)
		if err != nil {
			return nil, fmt.Errorf("httpclient node has invalid output_expr: %w", err)
		}
		conf.outExpr = program
	}
	return conf, nil
}

// applyDefaults fills unset fields with their defaults and derives the target
// URL (URL plus configured query parameters).
func (conf *Configuration) applyDefaults() error {
	if conf.Method == "" {
		conf.Method = defaultMethod
	}
	if conf.NumInstances <= 0 {
		conf.NumInstances = 1
	}
	if conf.RetryOn == nil {
		conf.RetryOn = slices.Clone(defaultRetryOn)
	}
	if conf.RetryBackoffMs == 0 {
		conf.RetryBackoffMs = 100
	}
	if conf.Timeout <= 0 {
		conf.Timeout = defaultTimeout
	}
	params := make(map[string]string, len(conf.Params))
	maps.Copy(params, conf.Params)
	conf.Params = params
	headers := make(map[string]string, len(conf.Headers))
	maps.Copy(headers, conf.Headers)
	conf.Headers = headers

	conf.forwarding = util.NewHeaderForwarding(conf.ForwardHeaders)

	conf.targetURL = conf.URL
	if len(conf.Params) > 0 || len(conf.ForwardParams) > 0 {
		parsed, err := url.Parse(conf.URL)
		if err != nil {
			return fmt.Errorf("httpclient node has an invalid url: %w", err)
		}
		base := *parsed
		conf.baseURL = &base
		query := parsed.Query()
		for k, v := range conf.Params {
			query.Set(k, v)
		}
		parsed.RawQuery = query.Encode()
		conf.targetURL = parsed.String()
	}
	return nil
}

func (conf *Configuration) setInputTemplate(templateStr string) {
	conf.InputTemplate = templateStr
	if templateStr != "" {
		conf.inTemplateObj, _ = util.BuildTemplate(templateStr, "inputTemplate")
	}
}

func (conf *Configuration) setOutputTemplate(templateStr string) {
	conf.OutputTemplate = templateStr
	if templateStr != "" {
		conf.outTemplateObj, _ = util.BuildTemplate(templateStr, "outputTemplate")
	}
}

// Ground builds the outgoing request event for an incoming event:
//
//   - the node's URL and method, with the query parameters of the original
//     request selected by ForwardParams and the configured Params;
//   - the headers of the original request selected by ForwardHeaders. These
//     come from the event's origin, so every node of a flow sees the caller's
//     headers, and the response headers of an earlier node are never sent on
//     as request headers;
//   - the Content-Type of the incoming event, which describes the body being
//     sent;
//   - the ID of the event (streams.EventIDHeader);
//   - the configured headers, which override all of the above.
//
// The incoming event is never modified: events are shared between ensemble
// branches.
func (c *Configuration) Ground(in streams.Event) (streams.Event, error) {
	return c.ground(in, in.GetBody())
}

// ground is Ground for a request whose body is already known. It does not
// read the body of the incoming event, which for an event carrying a typed
// part (a decoded frame, say) would serialize that part for nothing.
func (c *Configuration) ground(in streams.Event, body []byte) (streams.Event, error) {
	// An event that did not enter through a source has no origin: it is then
	// its own origin.
	originHeaders, originFields := in.GetHeaders(), in.GetFields()
	if origin := in.GetOrigin(); origin != nil {
		originHeaders, originFields = origin.Headers, origin.Fields
	}

	headers := c.forwarding.Select(originHeaders)
	if contentType := in.GetContentType(); contentType != "" {
		headers["Content-Type"] = contentType
	}
	if id := in.GetID(); id != "" {
		util.SetHeader(headers, streams.EventIDHeader, string(id))
	}
	for k, v := range c.Headers {
		util.SetHeader(headers, k, v)
	}

	fields := make(map[string]string, len(originFields)+len(c.Params))
	maps.Copy(fields, originFields)
	maps.Copy(fields, c.Params)

	target := c.targetFor(originFields)
	event, err := streams.NewGenericEvent(in.GetContext(), body, target, c.Method, headers, fields, 200)
	if err != nil {
		return nil, err
	}
	return event, nil
}
