// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package websocket

import (
	"maps"
	"net/http"
	"net/url"
)

type Configuration struct {
	URL     string            `json:"url"`
	MsgType int               `json:"msg_type"`
	Params  map[string]string `json:"params,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// MaxRetries is the number of reconnection attempts after the connection
	// is lost: 0 = do not reconnect (default), -1 = keep trying.
	MaxRetries int `json:"max_retries,omitempty"`
	// RetryBackoffMs is the wait before the first reconnection attempt, in
	// milliseconds; it doubles on each attempt, up to 30 s (default 1000).
	RetryBackoffMs int `json:"retry_backoff_ms,omitempty"`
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
