// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package model

import (
	"fmt"
	"sync"

	"github.com/ohler55/ojg/jp"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

type NodeType string

const (
	Sequence NodeType = "sequence"
	Ensemble NodeType = "ensemble"
	Switch   NodeType = "switch"
	Service  NodeType = "service"
	ForEach  NodeType = "foreach"
)

type WSMsgType string

const (
	TextMsg   WSMsgType = "text"
	BinaryMsg WSMsgType = "binary"
)

type ExecMode string

const (
	SyncMode  ExecMode = "sync"
	AsyncMode ExecMode = "async"
)

type MergeMode string

const (
	MergeModeConcat         MergeMode = "concat"
	MergeModeConcatTemplate MergeMode = "concat_template"
	MergeModeExpr           MergeMode = "expr"
)

// QueueSpec configures the queue on the edge entering a node.
type QueueSpec struct {
	// Size is the maximum number of events waiting for the node.
	Size int `json:"size"`
	// Overflow says what happens to an event that arrives when the queue is
	// full: "block" (default; the upstream waits), "drop_newest" (the
	// arriving event is discarded) or "drop_oldest" (the event that waited
	// longest is discarded).
	Overflow string `json:"overflow,omitempty"`
}

type Node struct {
	Type      NodeType   `json:"type"`
	Name      string     `json:"name,omitempty"`
	Nodes     []Node     `json:"nodes,omitempty"`
	Config    NodeConfig `json:"config,omitempty"`
	Condition string     `json:"condition,omitempty"`
	// When is the condition of a switch branch as a CEL expression (see
	// package expr). A branch has a Condition (JSONPath) or a When, not both.
	When string `json:"when,omitempty"`
	// Queue, when set, puts a bounded queue in front of the node.
	Queue               *QueueSpec `json:"queue,omitempty"`
	conditionExpression *jp.Expr
	// label is set by AssignLabels.
	label string
}

// Label returns how logs, metrics and error messages name the node: its name,
// or, for a node without one, the label AssignLabels gave it (its kind and
// position, such as switch-1).
func (n *Node) Label() string {
	if n.Name != "" {
		return n.Name
	}
	if n.label != "" {
		return n.label
	}
	return string(n.Type)
}

// AssignLabels gives every node of the tree rooted at root its label (see
// Label): a node without a name is named by its kind (the type of the node,
// or the kind of a service) and its position in the tree, counted from 1 in
// pre-order, such as switch-1 or transform-3. The labels depend only on the
// tree, so the checks at start-up and the running graph give the same ones.
func AssignLabels(root *Node) {
	count := 0
	var walk func(n *Node)
	walk = func(n *Node) {
		count++
		n.label = n.Name
		if n.label == "" {
			kind := string(n.Type)
			if n.Type == Service {
				kind = n.Config.Kind
			}
			n.label = fmt.Sprintf("%s-%d", kind, count)
		}
		for i := range n.Nodes {
			walk(&n.Nodes[i])
		}
	}
	if root != nil {
		walk(root)
	}
}

func (n *Node) ConditionExpression() jp.Expr {
	if n.conditionExpression == nil {
		exprText := n.Condition
		if exprText == "" {
			exprText = "$"
		}
		x, _ := util.BuildJSONPathExpression(exprText)
		n.conditionExpression = &x
	}
	return *n.conditionExpression
}

type NodeConfig struct {
	Kind string                 `json:"kind"`
	Spec map[string]interface{} `json:"spec,omitempty"`
	// NodeName is the name of the node this configuration belongs to (or a
	// generated one for an unnamed node). It is set by the application, not
	// read from the graph, and identifies the node in logs and metrics.
	NodeName    string     `json:"-"`
	mu          sync.Mutex //nolint:govet // mutex must not be copied; always use *NodeConfig
	configCache *any
}

// ConfigCache returns the cached parsed configuration, or nil if not yet set.
func (c *NodeConfig) ConfigCache() *any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.configCache
}

// SetConfigCache stores a parsed configuration. Only the first call takes effect;
// subsequent calls are no-ops, making this safe for concurrent use.
func (c *NodeConfig) SetConfigCache(t any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.configCache == nil {
		c.configCache = &t
	}
}

type InputSpec struct {
	Kind string                 `json:"kind"`
	Spec map[string]interface{} `json:"spec,omitempty"`
}
type OutputSpec struct {
	Kind string                 `json:"kind"`
	Spec map[string]interface{} `json:"spec,omitempty"`
}

// OutputEntry is an element in the Graph.Outputs list.
// Enabled controls whether this sink is active; defaults to false, so every
// entry must opt-in explicitly (or be enabled at runtime via run arguments).
type OutputEntry struct {
	OutputSpec `json:",inline"`
	Enabled    bool `json:"enabled"`
}

type Graph struct {
	Input   *InputSpec    `json:"input"`
	Flow    *Node         `json:"flow"`
	Output  *OutputSpec   `json:"output,omitempty"`
	Outputs []OutputEntry `json:"outputs,omitempty"`
	Error   *OutputSpec   `json:"error,omitempty"`
	// Expressions holds the settings of the graph's CEL expressions.
	Expressions *ExpressionSettings `json:"expressions,omitempty"`
	// Media holds the settings of the processing of images.
	Media *MediaSettings `json:"media,omitempty"`
}

// MediaSettings configures the processing of images in a graph: by the media
// node, and by the expressions that read pixels (see package payload).
type MediaSettings struct {
	// MaxImagePixels is the number of pixels (width times height) above
	// which an encoded image is refused (the event fails with 422) instead
	// of decoded. 0 (default) uses payload.DefaultMaxImagePixels.
	MaxImagePixels int64 `json:"max_image_pixels,omitempty"`
}

// ExpressionSettings configures the evaluation of the CEL expressions of a
// graph (see package expr).
type ExpressionSettings struct {
	// CostLimit is the evaluation cost one expression may reach for one
	// event before it is stopped and the event fails. 0 (default) uses
	// expr.DefaultCostLimit.
	CostLimit int64 `json:"cost_limit,omitempty"`
}
