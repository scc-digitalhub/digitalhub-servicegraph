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

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

const (
	defaultMethod = "POST"
)

type Configuration struct {
	URL            string            `json:"url"`
	Method         string            `json:"method"`
	Params         map[string]string `json:"params,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	NumInstances   int               `json:"num_instances,omitempty"`
	InputTemplate  string            `json:"input_template,omitempty"`
	OutputTemplate string            `json:"output_template,omitempty"`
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
	// targetURL is URL with the configured Params appended as query parameters.
	targetURL string
}

// defaultRetryOn lists the response status codes retried when RetryOn is unset.
var defaultRetryOn = []int{500, 502, 503, 504}

// skippedRequestHeaders are headers of the incoming event that are never
// copied onto the outgoing request: hop-by-hop headers, headers the transport
// computes itself, and Accept-Encoding (forwarding it would disable the
// transport's transparent decompression and hand compressed bodies to the
// next node). Headers set explicitly in the node configuration always apply.
var skippedRequestHeaders = map[string]bool{
	"Accept-Encoding":     true,
	"Connection":          true,
	"Content-Encoding":    true,
	"Content-Length":      true,
	"Host":                true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Proxy-Connection":    true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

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
	if err := conf.applyDefaults(); err != nil {
		return nil, err
	}
	allowedMethods := []string{http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace}
	if !slices.Contains(allowedMethods, strings.ToUpper(conf.Method)) {
		return nil, errors.New("httpclient node requires a valid method")
	}
	if conf.NumInstances < 0 {
		return nil, errors.New("httpclient node requires a valid number of instances")
	}
	if conf.MaxRetries < 0 {
		return nil, errors.New("httpclient node requires a non-negative max_retries")
	}
	if conf.RetryBackoffMs < 0 {
		return nil, errors.New("httpclient node requires a non-negative retry_backoff_ms")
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
	params := make(map[string]string, len(conf.Params))
	maps.Copy(params, conf.Params)
	conf.Params = params
	headers := make(map[string]string, len(conf.Headers))
	maps.Copy(headers, conf.Headers)
	conf.Headers = headers

	conf.targetURL = conf.URL
	if len(conf.Params) > 0 {
		parsed, err := url.Parse(conf.URL)
		if err != nil {
			return fmt.Errorf("httpclient node has an invalid url: %w", err)
		}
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

// Ground builds the outgoing request event for an incoming event: the node's
// URL (with configured query parameters) and method, the incoming headers
// minus skippedRequestHeaders, and the configured headers on top.
//
// The incoming event is never modified: events are shared between ensemble
// branches, so its header and field maps must be treated as read-only.
func (c *Configuration) Ground(in streams.Event) (streams.Event, error) {
	inHeaders := in.GetHeaders()
	headers := make(map[string]string, len(inHeaders)+len(c.Headers))
	for k, v := range inHeaders {
		if skippedRequestHeaders[http.CanonicalHeaderKey(k)] {
			continue
		}
		headers[k] = v
	}
	for k, v := range c.Headers {
		// A configured header replaces an incoming one regardless of case.
		for existing := range headers {
			if existing != k && strings.EqualFold(existing, k) {
				delete(headers, existing)
			}
		}
		headers[k] = v
	}

	inFields := in.GetFields()
	fields := make(map[string]string, len(inFields)+len(c.Params))
	maps.Copy(fields, inFields)
	maps.Copy(fields, c.Params)

	target := c.targetURL
	if target == "" {
		target = c.URL
	}
	event, err := streams.NewGenericEvent(in.GetContext(), in.GetBody(), target, c.Method, headers, fields, 200)
	if err != nil {
		return nil, err
	}
	return event, nil
}
