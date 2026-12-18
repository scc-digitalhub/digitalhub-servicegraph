// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package wsclient

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"text/template"

	ws "github.com/gorilla/websocket"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type Configuration struct {
	URL string `json:"url"`
	// MsgType is the WebSocket message type: 1 = text, 2 = binary.
	MsgType int `json:"msg_type"`
	// Params are appended to the URL as query parameters.
	Params map[string]string `json:"params,omitempty"`
	// Headers are sent with the opening handshake.
	Headers        map[string]string `json:"headers,omitempty"`
	InputTemplate  string            `json:"input_template,omitempty"`
	OutputTemplate string            `json:"output_template,omitempty"`
	// InputExpr is a CEL expression over the incoming event that produces
	// the message to send; OutputExpr is one over a received message that
	// produces the body of the resulting event (see package expr). Each is
	// an alternative to the corresponding template.
	InputExpr  string `json:"input_expr,omitempty"`
	OutputExpr string `json:"output_expr,omitempty"`
	// MaxRetries is the number of reconnection attempts after a connection
	// failure. 0 = no reconnect (default), a negative value = unlimited
	// reconnects.
	MaxRetries int `json:"max_retries,omitempty"`
	// RetryBackoffMs is the initial backoff in milliseconds between reconnection
	// attempts. Doubles each attempt, capped at 30 s. Defaults to 1000 ms.
	RetryBackoffMs int `json:"retry_backoff_ms,omitempty"`
	inTemplateObj  *template.Template
	outTemplateObj *template.Template
	inExpr         *expr.Program
	outExpr        *expr.Program
	// name is the label of the node, which its errors name.
	name string
}

// failure returns err as the failure of the node: its message names the node.
func (c *Configuration) failure(err error) error {
	name := c.name
	if name == "" {
		name = "websocket"
	}
	return fmt.Errorf("node %q: %w", name, err)
}

func NewConfiguration(url string, params, headers map[string]string, msgType int) *Configuration {
	conf := &Configuration{
		URL:     url,
		Params:  make(map[string]string),
		Headers: make(map[string]string),
		MsgType: msgType,
	}

	if params != nil {
		maps.Copy(conf.Params, params)
	}
	if headers != nil {
		maps.Copy(conf.Headers, headers)
	}

	return conf
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), compile templates, validate. Both Validate
// and Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	// "msgType" (any capitalisation) was the only spelling accepted before the
	// documented "msg_type" key was wired up; keep accepting it.
	normalized := make(map[string]any, len(spec))
	for k, v := range spec {
		if strings.EqualFold(k, "msgtype") {
			k = "msg_type"
		}
		normalized[k] = v
	}
	parsed := &Configuration{}
	if err := util.Convert(normalized, parsed); err != nil {
		return nil, err
	}
	if parsed.URL == "" {
		return nil, fmt.Errorf("wsclient node requires a valid URL")
	}
	if parsed.RetryBackoffMs < 0 {
		return nil, fmt.Errorf("wsclient node requires a non-negative retry_backoff_ms")
	}
	if parsed.MsgType != ws.TextMessage && parsed.MsgType != ws.BinaryMessage {
		return nil, fmt.Errorf("wsclient node requires a valid message type")
	}
	if _, err := parsed.dialURL(); err != nil {
		return nil, fmt.Errorf("wsclient node has an invalid URL: %w", err)
	}
	conf := NewConfiguration(parsed.URL, parsed.Params, parsed.Headers, parsed.MsgType)
	conf.MaxRetries = parsed.MaxRetries
	conf.RetryBackoffMs = parsed.RetryBackoffMs
	if parsed.InputTemplate != "" {
		tmpl, err := util.BuildTemplate(parsed.InputTemplate, "inputTemplate")
		if err != nil {
			return nil, fmt.Errorf("wsclient node has invalid input_template: %w", err)
		}
		conf.InputTemplate, conf.inTemplateObj = parsed.InputTemplate, tmpl
	}
	if parsed.OutputTemplate != "" {
		tmpl, err := util.BuildTemplate(parsed.OutputTemplate, "outputTemplate")
		if err != nil {
			return nil, fmt.Errorf("wsclient node has invalid output_template: %w", err)
		}
		conf.OutputTemplate, conf.outTemplateObj = parsed.OutputTemplate, tmpl
	}
	if parsed.InputExpr != "" {
		if parsed.InputTemplate != "" {
			return nil, fmt.Errorf("wsclient node has both input_template and input_expr: set one")
		}
		program, err := expr.Compile(parsed.InputExpr)
		if err != nil {
			return nil, fmt.Errorf("wsclient node has invalid input_expr: %w", err)
		}
		conf.InputExpr, conf.inExpr = parsed.InputExpr, program
	}
	if parsed.OutputExpr != "" {
		if parsed.OutputTemplate != "" {
			return nil, fmt.Errorf("wsclient node has both output_template and output_expr: set one")
		}
		program, err := expr.Compile(parsed.OutputExpr)
		if err != nil {
			return nil, fmt.Errorf("wsclient node has invalid output_expr: %w", err)
		}
		conf.OutputExpr, conf.outExpr = parsed.OutputExpr, program
	}
	return conf, nil
}

// dialURL returns URL with the configured Params appended as query parameters.
func (conf *Configuration) dialURL() (string, error) {
	if len(conf.Params) == 0 {
		return conf.URL, nil
	}
	parsed, err := url.Parse(conf.URL)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	for k, v := range conf.Params {
		query.Set(k, v)
	}
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}

// dialHeader returns the configured Headers as an http.Header for the handshake.
func (conf *Configuration) dialHeader() http.Header {
	if len(conf.Headers) == 0 {
		return nil
	}
	header := http.Header{}
	for k, v := range conf.Headers {
		header.Set(k, v)
	}
	return header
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
