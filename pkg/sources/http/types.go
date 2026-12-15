// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

const (
	defaultServerPort  = 8080
	defaultReadTimeout = 10 * time.Second
	// writeTimeoutMargin is added to the process timeout to derive the default
	// write timeout: the server's write timeout covers the whole handling of a
	// request, so it must outlast the processing it waits for, with room left
	// to write the reply (or the timeout error).
	writeTimeoutMargin    = 5 * time.Second
	defaultProcessTimeout = 30 * time.Second
	defaultMaxInputSize   = 10 * 1024 * 1024 // 10MB in bytes
)

type Configuration struct {
	// Host is the address to listen on (an IP address or host name). Empty
	// (the default) listens on all interfaces; "127.0.0.1" accepts local
	// connections only.
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port"`
	ReadTimeout int    `json:"read_timeout,omitempty"`
	// WriteTimeout bounds the handling of a request, from the moment its
	// headers are read to the end of the response write. When unset it is
	// derived from ProcessTimeout (plus writeTimeoutMargin).
	WriteTimeout   int   `json:"write_timeout,omitempty"`
	ProcessTimeout int   `json:"process_timeout,omitempty"`
	MaxInputSize   int64 `json:"max_input_size,omitempty"`
	// ResponseHeaders lists additional headers of the result event that are
	// copied to the HTTP response in synchronous mode (case-insensitive), on
	// top of defaultResponseHeaders. Everything else produced by the pipeline
	// (upstream Set-Cookie, Server, framing headers, ...) is not forwarded.
	ResponseHeaders []string `json:"response_headers,omitempty"`
}

// defaultResponseHeaders are the result-event headers always copied to the
// HTTP response in synchronous mode.
var defaultResponseHeaders = []string{"Content-Type", "Content-Language", "Content-Disposition", "Retry-After"}

// forwardsResponseHeader reports whether the named result-event header is
// copied to the HTTP response. Content-Length is never forwarded: it is
// computed from the body actually written.
func (c *Configuration) forwardsResponseHeader(name string) bool {
	// Content-Length is computed from the body; the event ID header is set by
	// the source itself.
	if strings.EqualFold(name, "Content-Length") || strings.EqualFold(name, streams.EventIDHeader) {
		return false
	}
	for _, allowed := range defaultResponseHeaders {
		if strings.EqualFold(allowed, name) {
			return true
		}
	}
	for _, allowed := range c.ResponseHeaders {
		if strings.EqualFold(allowed, name) {
			return true
		}
	}
	return false
}

// parseConfiguration is the single entry point turning a source spec into a
// Configuration: decode (strict), validate, apply defaults. Both Validate and
// Convert use it so they always agree.
//
// An omitted port means the documented default (8080); an explicit "port: 0"
// asks the OS for a free port.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if conf.Port < 0 || conf.Port > 65535 {
		return nil, fmt.Errorf("invalid port number: %d", conf.Port)
	}
	if conf.ReadTimeout < 0 {
		return nil, fmt.Errorf("invalid read timeout: %d", conf.ReadTimeout)
	}
	if conf.WriteTimeout < 0 {
		return nil, fmt.Errorf("invalid write timeout: %d", conf.WriteTimeout)
	}
	if conf.ProcessTimeout < 0 {
		return nil, fmt.Errorf("invalid process timeout: %d", conf.ProcessTimeout)
	}
	if conf.MaxInputSize < 0 {
		return nil, fmt.Errorf("invalid max input size: %d", conf.MaxInputSize)
	}
	port := conf.Port
	if _, set := spec["port"]; !set {
		port = defaultServerPort
	}
	withDefaults := NewConfiguration(port, conf.ReadTimeout, conf.WriteTimeout, conf.ProcessTimeout, conf.MaxInputSize)
	withDefaults.ResponseHeaders = conf.ResponseHeaders
	withDefaults.Host = strings.TrimSpace(conf.Host)
	if withDefaults.WriteTimeout <= withDefaults.ProcessTimeout {
		// Explicitly configured: honour it, but say what it implies.
		slog.Warn("http source: write_timeout does not exceed process_timeout; a request that takes longer than write_timeout has its connection closed without a reply",
			slog.Int("write_timeout", withDefaults.WriteTimeout),
			slog.Int("process_timeout", withDefaults.ProcessTimeout))
	}
	return withDefaults, nil
}

type HTTPEvent struct {
	streams.GenericEvent
	r         *http.Request
	body      []byte
	timestamp time.Time
	ctx       context.Context
}

// ErrBodyTooLarge is returned when a request body exceeds the configured
// max_input_size; the source answers 413.
var ErrBodyTooLarge = errors.New("request body exceeds max_input_size")

// NewHTTPEvent reads the request into an event whose context is the
// request's context.
func NewHTTPEvent(r *http.Request, maxInputSize int64) (*HTTPEvent, error) {
	return NewHTTPEventAsync(r.Context(), r, maxInputSize)
}

// NewHTTPEventAsync reads the request into an event with the given context.
// A body larger than maxInputSize is rejected with ErrBodyTooLarge rather than
// cut short: a truncated image or JSON document would be processed as if it
// were complete.
func NewHTTPEventAsync(ctx context.Context, r *http.Request, maxInputSize int64) (*HTTPEvent, error) {
	event := &HTTPEvent{ctx: ctx}
	defer r.Body.Close()

	// Read one byte more than allowed, to tell "exactly the limit" from
	// "over". (The largest limit has no byte more: maxInputSize+1 would wrap
	// to a negative limit, and every body would be read as empty.)
	readLimit := maxInputSize
	if readLimit < math.MaxInt64 {
		readLimit++
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, readLimit))
	if err != nil {
		return nil, errors.New("failed to read request body")
	}
	if int64(len(body)) > maxInputSize {
		return nil, ErrBodyTooLarge
	}
	event.body = body

	event.r = r
	event.timestamp = time.Now()
	return event, nil
}

// GetContentType returns the content type of the body
func (e *HTTPEvent) GetContentType() string {
	return e.GetHeader("Content-Type")
}

// GetBody returns the body of the event
func (e *HTTPEvent) GetBody() []byte {
	return e.body
}

func (e *HTTPEvent) GetURL() string {
	return e.r.URL.String()
}

// GetHeader returns the header by name as an string
func (e *HTTPEvent) GetHeader(key string) string {
	return e.r.Header.Get(key)
}

// GetHeaders loads all headers into a map of string / string
func (e *HTTPEvent) GetHeaders() map[string]string {
	headers := make(map[string]string)
	for key, value := range e.r.Header {
		headers[string(key)] = strings.Join(value, ",")
	}
	return headers
}

// GetPath returns the method of the event, if applicable
func (e *HTTPEvent) GetMethod() string {
	return string(e.r.Method)
}

// GetPath returns the path of the event
func (e *HTTPEvent) GetPath() string {
	return string(e.r.URL.Path)
}

// GetFieldByteSlice returns the field by name as string
func (e *HTTPEvent) GetField(key string) string {
	return e.r.URL.Query().Get(key)
}

// GetFields loads all fields into a map of string / string
func (e *HTTPEvent) GetFields() map[string]string {
	fields := make(map[string]string)
	for key, value := range e.r.URL.Query() {
		fields[string(key)] = strings.Join(value, ",")
	}

	return fields
}

// GetTimestamp returns when the event originated
func (e *HTTPEvent) GetTimestamp() time.Time {
	return e.timestamp
}

func (e *HTTPEvent) GetContext() context.Context {
	return e.ctx
}

func NewConfiguration(port, readTimeout, writeTimeout, processTimeout int, maxInputSize int64) *Configuration {

	newConfiguration := &Configuration{
		Port:           port,
		ReadTimeout:    readTimeout,
		WriteTimeout:   writeTimeout,
		ProcessTimeout: processTimeout,
		MaxInputSize:   maxInputSize,
	}
	if port < 0 {
		newConfiguration.Port = defaultServerPort
	}
	if readTimeout == 0 {
		newConfiguration.ReadTimeout = int(defaultReadTimeout.Seconds())
	}
	if processTimeout == 0 {
		newConfiguration.ProcessTimeout = int(defaultProcessTimeout.Seconds())
	}
	if writeTimeout == 0 {
		// Derived from the (defaulted) process timeout: a fixed default shorter
		// than the process timeout would drop the connection of a slow
		// pipeline before its reply, or its timeout error, could be written.
		newConfiguration.WriteTimeout = newConfiguration.ProcessTimeout + int(writeTimeoutMargin.Seconds())
	}
	if maxInputSize == 0 {
		newConfiguration.MaxInputSize = defaultMaxInputSize
	}

	return newConfiguration
}
