// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"fmt"
	"sort"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
)

// Warnings returns what is valid in a graph and should not be left in one
// that is written anew: it starts and runs, and something about it is likely
// not what was meant.
//
//   - A node that calls over HTTP, or a webhook sink, that does not say
//     which headers of the caller it forwards: it forwards them all,
//     credentials included.
//   - A credential written in the file instead of taken from the
//     environment. This is looked for in source, the text of the graph file
//     before its ${VAR} placeholders are replaced; with no source it is not
//     looked for.
//   - Nodes without a name.
//   - A camera source in front of a node that calls a service, with no queue
//     on the way: a service slower than the stream makes the graph fall
//     behind.
//
// The graph must be a valid one (see Diagnose).
func Warnings(graph model.Graph, source []byte) []Diagnostic {
	var found []Diagnostic
	warn := func(node, path, format string, args ...any) {
		found = append(found, Diagnostic{Severity: SeverityWarning, Node: node, Path: path, Message: fmt.Sprintf(format, args...)})
	}
	if graph.Flow == nil || graph.Input == nil {
		return nil
	}
	model.AssignLabels(graph.Flow)

	// Headers forwarded without saying which.
	const forwardsAll = "%s does not set forward_headers, so it sends every header of the caller on, credentials included: set forward_headers to [] or to the names to forward"
	var unnamed []string
	var walk func(node *model.Node, path string)
	walk = func(node *model.Node, path string) {
		if node.Name == "" {
			unnamed = append(unnamed, node.Label())
		}
		if node.Type == model.Service && node.Config.Kind == "http" {
			if _, set := node.Config.Spec["forward_headers"]; !set {
				warn(node.Label(), path+".config.spec", forwardsAll, fmt.Sprintf("node %q", node.Label()))
			}
		}
		for i := range node.Nodes {
			walk(&node.Nodes[i], fmt.Sprintf("%s.nodes[%d]", path, i))
		}
	}
	walk(graph.Flow, "flow")
	sinkForwards := func(sink *model.OutputSpec, path string) {
		if sink != nil && sink.Kind == "webhook" {
			if _, set := sink.Spec["forward_headers"]; !set {
				warn("", path+".spec", forwardsAll, "the webhook sink")
			}
		}
	}
	sinkForwards(graph.Output, "output")
	for i := range graph.Outputs {
		sinkForwards(&graph.Outputs[i].OutputSpec, fmt.Sprintf("outputs[%d]", i))
	}
	sinkForwards(graph.Error, "error")

	// Credentials written in the file.
	if len(source) > 0 {
		var document any
		if err := yaml.Unmarshal(source, &document); err == nil {
			for _, literal := range literalCredentials(document, "", false) {
				warn("", literal, "%s is a credential written in the file: take it from the environment (\"${NAME:-}\")", literal)
			}
		}
	}

	if len(unnamed) > 0 {
		warn("", "flow", "%d node(s) have no name (%s): name every node, as logs, metrics, run arguments and the trace of a dry run use the names",
			len(unnamed), strings.Join(unnamed, ", "))
	}

	// A camera in front of a service, with no queue on the way.
	if cameraSources[graph.Input.Kind] {
		if node, path := firstCallWithoutQueue(graph.Flow, "flow", false); node != nil {
			warn(node.Label(), path, "the %s source feeds node %q, which calls a service, and no queue is in front of it: when the service is slower than the stream the graph falls behind. Give the node, or one before it, a queue (queue: {size: 2, overflow: drop_oldest})",
				graph.Input.Kind, node.Label())
		}
	}
	return found
}

// cameraSources are the kinds of source that deliver events at the pace of
// a camera, whatever the graph does with them.
var cameraSources = map[string]bool{"mjpeg": true, "rtsp": true}

// firstCallWithoutQueue returns the first node, in the order of the flow,
// that calls a service and has no queue on it or on a node before it on the
// way from the source.
func firstCallWithoutQueue(node *model.Node, path string, queued bool) (*model.Node, string) {
	queued = queued || node.Queue != nil
	if node.Type == model.Service {
		if !queued && callsService(node.Config.Kind) {
			return node, path
		}
		return nil, ""
	}
	for i := range node.Nodes {
		child := &node.Nodes[i]
		childPath := fmt.Sprintf("%s.nodes[%d]", path, i)
		if found, where := firstCallWithoutQueue(child, childPath, queued); found != nil {
			return found, where
		}
		// In a sequence a queue on one step is in front of the steps after.
		if node.Type == model.Sequence && hasQueue(child) {
			queued = true
		}
	}
	return nil, ""
}

func hasQueue(node *model.Node) bool {
	if node.Queue != nil {
		return true
	}
	// A sequence passes every event through all its steps.
	if node.Type == model.Sequence {
		for i := range node.Nodes {
			if hasQueue(&node.Nodes[i]) {
				return true
			}
		}
	}
	return false
}

// callsService says whether a kind of node calls a service outside the
// graph.
func callsService(kind string) bool {
	switch kind {
	case "http", "openai", "openinference", "websocket":
		return true
	}
	return false
}

// credentialHeaders are the headers that carry a credential.
var credentialHeaders = map[string]bool{"authorization": true, "proxy-authorization": true, "x-api-key": true, "api-key": true}

// literalCredentials returns the paths, in a graph file as written, of the
// credentials that are not taken from the environment: an api_key, or a
// header that carries a credential, whose value has no ${VAR} placeholder.
func literalCredentials(value any, path string, inHeaders bool) []string {
	var found []string
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			where := key
			if path != "" {
				where = path + "." + key
			}
			lower := strings.ToLower(key)
			if text, ok := v[key].(string); ok {
				if (lower == "api_key" || (inHeaders && credentialHeaders[lower])) && text != "" && !strings.Contains(text, "${") {
					found = append(found, where)
				}
				continue
			}
			found = append(found, literalCredentials(v[key], where, lower == "headers")...)
		}
	case []any:
		for i, element := range v {
			found = append(found, literalCredentials(element, fmt.Sprintf("%s[%d]", path, i), false)...)
		}
	}
	return found
}
