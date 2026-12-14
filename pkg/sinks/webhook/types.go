// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package webhook

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type Configuration struct {
	URL         string            `json:"url"`
	Params      map[string]string `json:"params,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Parallelism int               `json:"parallelism,omitempty"`
	// ForwardHeaders selects which headers of the original request are sent
	// with the webhook call (see util.HeaderForwarding). Omitted: all. An
	// empty list: none. A list: exactly those names ("*" for all).
	ForwardHeaders *[]string `json:"forward_headers,omitempty"`
	forwarding     util.HeaderForwarding
}

const defaultParallelism = 1

// parseConfiguration is the single entry point turning a sink spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.URL == "" {
		return nil, fmt.Errorf("url is required for webhook sink")
	}
	if conf.Parallelism < 0 {
		return nil, fmt.Errorf("parallelism must be non-negative for webhook sink")
	}
	forwardHeaders := conf.ForwardHeaders
	conf = NewConfiguration(conf.URL, conf.Params, conf.Headers, conf.Parallelism)
	conf.ForwardHeaders = forwardHeaders
	conf.forwarding = util.NewHeaderForwarding(forwardHeaders)
	if _, err := conf.targetURL(); err != nil {
		return nil, fmt.Errorf("invalid url for webhook sink: %w", err)
	}
	return conf, nil
}

// targetURL returns URL with the configured Params appended as query parameters.
func (c *Configuration) targetURL() (string, error) {
	if len(c.Params) == 0 {
		return c.URL, nil
	}
	parsed, err := url.Parse(c.URL)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	for k, v := range c.Params {
		query.Set(k, v)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

func NewConfiguration(url string, params, headers map[string]string, parallelism int) *Configuration {
	conf := &Configuration{
		URL:         url,
		Params:      make(map[string]string),
		Headers:     make(map[string]string),
		Parallelism: parallelism,
	}
	if params != nil {
		maps.Copy(conf.Params, params)
	}
	if headers != nil {
		maps.Copy(conf.Headers, headers)
	}
	if parallelism <= 0 {
		// Zero workers would never read the sink's input and stall the pipeline.
		conf.Parallelism = defaultParallelism
	}

	return conf
}

// Ground builds the outgoing request event: the configured URL (with query
// parameters), POST, the headers of the original request selected by
// ForwardHeaders, the Content-Type of the event being delivered, and the
// configured headers on top. The incoming event is not modified (events may be
// shared between sinks).
func (c *Configuration) Ground(in streams.Event) (streams.Event, error) {
	target, err := c.targetURL()
	if err != nil {
		return nil, err
	}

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

	event, err := streams.NewGenericEvent(in.GetContext(), in.GetBody(), target, http.MethodPost, headers, fields, 200)
	if err != nil {
		return nil, err
	}
	return event, nil
}
