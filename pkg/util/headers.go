// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"net/http"
	"strings"
)

// HeaderForwarding decides which headers of the original request a node (or
// sink) passes on to the service it calls. It is selected by the
// "forward_headers" list of the node or sink spec:
//
//   - omitted: all headers are forwarded;
//   - an empty list: no header is forwarded;
//   - a list of names: exactly those headers are forwarded ("*" stands for
//     all).
//
// "All" includes credentials such as Authorization and Cookie: give an
// explicit list to keep them from a service that should not see them.
//
// Headers that describe the connection or the framing of one particular
// message (see neverForwarded) are not forwarded in any configuration.
//
// The zero value is the policy for an omitted setting: forward all.
type HeaderForwarding struct {
	restricted bool            // a list was given: forward only what it names
	all        bool            // the list contains "*"
	names      map[string]bool // canonical header names
}

// NewHeaderForwarding builds the policy for a "forward_headers" setting; a nil
// list means the setting was omitted (forward all), which is different from
// an empty list (forward none).
func NewHeaderForwarding(names *[]string) HeaderForwarding {
	if names == nil {
		return HeaderForwarding{}
	}
	f := HeaderForwarding{restricted: true, names: make(map[string]bool, len(*names))}
	for _, name := range *names {
		name = strings.TrimSpace(name)
		if name == "*" {
			f.all = true
			continue
		}
		if name != "" {
			f.names[http.CanonicalHeaderKey(name)] = true
		}
	}
	return f
}

// neverForwarded lists hop-by-hop headers and headers that describe the body
// or framing of a specific message. The transport computes them for the
// outgoing request; Content-Type is taken from the event being sent,
// forwarding Accept-Encoding would disable the transport's transparent
// decompression, and Expect (100-continue) concerns only the caller's own
// upload, which has already been read in full.
var neverForwarded = map[string]bool{
	"Accept-Encoding":     true,
	"Connection":          true,
	"Content-Encoding":    true,
	"Content-Length":      true,
	"Content-Type":        true,
	"Expect":              true,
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

// Allows reports whether the named header is forwarded.
func (f HeaderForwarding) Allows(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	if neverForwarded[canonical] {
		return false
	}
	return !f.restricted || f.all || f.names[canonical]
}

// Select returns the headers that are forwarded, as a new map.
func (f HeaderForwarding) Select(headers map[string]string) map[string]string {
	selected := make(map[string]string, len(headers))
	for name, value := range headers {
		if f.Allows(name) {
			selected[name] = value
		}
	}
	return selected
}

// SetHeader sets a header in the map, replacing any entry with the same name
// in a different case.
func SetHeader(headers map[string]string, name, value string) {
	for existing := range headers {
		if existing != name && strings.EqualFold(existing, name) {
			delete(headers, existing)
		}
	}
	headers[name] = value
}

// GetHeader returns the value of the named header, ignoring the case of the
// name, and "" when the map does not have it.
func GetHeader(headers map[string]string, name string) string {
	if value, ok := headers[name]; ok {
		return value
	}
	for existing, value := range headers {
		if strings.EqualFold(existing, name) {
			return value
		}
	}
	return ""
}

// HasHeader reports whether the map has the named header, ignoring the case
// of the name.
func HasHeader(headers map[string]string, name string) bool {
	if _, ok := headers[name]; ok {
		return true
	}
	for existing := range headers {
		if strings.EqualFold(existing, name) {
			return true
		}
	}
	return false
}
