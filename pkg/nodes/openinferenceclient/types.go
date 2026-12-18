package openinferenceclient

// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Configuration holds the configuration for the OpenInference gRPC client
type Configuration struct {
	// Address is the gRPC server address (host:port)
	Address string `json:"address"`
	// ModelName is the name of the model to use for inference
	ModelName string `json:"model_name"`
	// ModelVersion is the version of the model (optional)
	ModelVersion string `json:"model_version,omitempty"`
	// Params are additional parameters to pass to the model. Values may be
	// strings, booleans or numbers; whole numbers are sent as integers,
	// fractional numbers as text (see inferParameter).
	Params map[string]any `json:"params,omitempty"`
	// NumInstances specifies the number of parallel worker goroutines
	NumInstances int `json:"num_instances,omitempty"`
	// InputTensorSpec defines how to convert input data to tensors
	// This can be a template that produces a JSON representation of the input tensors
	InputTensorSpec []TensorSpec `json:"input_tensor_spec,omitempty"`
	// OutputTensorSpec lists output tensors of the model. It is optional and
	// not used to read the response: every output of the response is
	// returned. Kept so that the graphs that set it still start.
	// This can be a template to process the response
	OutputTensorSpec []TensorSpec `json:"output_tensor_spec,omitempty"`
	// Timeout for gRPC calls in seconds
	Timeout int `json:"timeout,omitempty"`
	// Protocol to use: "grpc" or "rest". Defaults to "grpc" if empty.
	Protocol string `json:"protocol,omitempty"`
	// MaxRetries is the number of retries on transient inference errors.
	// 0 = no retries.
	MaxRetries int `json:"max_retries,omitempty"`
	// RetryBackoffMs is the initial backoff in milliseconds between retries.
	// Doubles each attempt, capped at 5 s. Defaults to 100 ms.
	RetryBackoffMs int `json:"retry_backoff_ms,omitempty"`

	// CircuitBreaker, when set, stops calling an inference server that keeps
	// failing (see resilience.Breaker). A call counts as failed when the
	// server could not be reached, timed out, was overloaded or reported an
	// internal error.
	CircuitBreaker *resilience.BreakerConfig `json:"circuit_breaker,omitempty"`

	InputTemplates []InputTemplateSpec `json:"input_templates,omitempty"`
	OutputTemplate string              `json:"output_template,omitempty"`

	// InputExprs are CEL expressions over the incoming event, one per input
	// tensor, that produce the data of the tensor: bytes (the raw contents of
	// the tensor), or a flat list of values or a single value, as for an
	// input template. OutputExpr is a CEL expression over the response (the
	// JSON document the node would otherwise produce) that produces the body
	// of the resulting event. See package expr. Each is an alternative to
	// the corresponding template.
	InputExprs []InputExprSpec `json:"input_exprs,omitempty"`
	OutputExpr string          `json:"output_expr,omitempty"`

	// Internal template objects (compiled from specs)
	inputTemplateObjMap map[string]*template.Template
	outputTemplateObj   *template.Template
	// Compiled expressions.
	inputExprMap map[string]*expr.Program
	outputExpr   *expr.Program
}

// TensorSpec defines a single tensor specification
type TensorSpec struct {
	// Name of the tensor
	Name string `json:"name"`
	// DataType of the tensor (BOOL, INT8, UINT8, INT16, UINT16, INT32, UINT32, INT64, UINT64, FP16, FP32, FP64, BYTES)
	DataType string `json:"datatype"`
	// Shape of the tensor (e.g., [1, 224, 224, 3])
	Shape []int64 `json:"shape"`
	// DataField is accepted and not used.
	// If not specified, the entire input body is used
	DataField string `json:"data_field,omitempty"`
}

// InputExprSpec is the expression producing the data of one input tensor.
type InputExprSpec struct {
	// Name of the input tensor (as in input_tensor_spec).
	Name string `json:"name"`
	// Expr is the CEL expression.
	Expr string `json:"expr"`
}

type InputTemplateSpec struct {
	Name string `json:"name"`
	// Template string to generate input tensor specification JSON
	Template string `json:"template"`
}

const (
	defaultNumInstances = 1
	defaultTimeout      = 30 // seconds
	defaultProtocol     = "grpc"
)

// NewConfiguration creates a new Configuration with default values
func NewConfiguration(address, modelName string) *Configuration {
	conf := &Configuration{
		Address:             address,
		ModelName:           modelName,
		inputTemplateObjMap: make(map[string]*template.Template),
	}
	conf.applyDefaults()
	return conf
}

// applyDefaults fills unset fields with the documented defaults.
func (conf *Configuration) applyDefaults() {
	if conf.NumInstances <= 0 {
		conf.NumInstances = defaultNumInstances
	}
	if conf.Timeout <= 0 {
		conf.Timeout = defaultTimeout
	}
	if conf.Protocol == "" {
		conf.Protocol = defaultProtocol
	}
	conf.Protocol = strings.ToLower(conf.Protocol)
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), validate, apply defaults, compile templates.
// Both Validate and Convert use it so they always agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}

	if conf.Address == "" {
		return nil, errors.New("openinference node requires an address")
	}
	if conf.ModelName == "" {
		return nil, errors.New("openinference node requires a model_name")
	}
	if conf.NumInstances < 0 {
		return nil, errors.New("openinference node requires a non-negative num_instances")
	}
	if conf.Timeout < 0 {
		return nil, errors.New("openinference node requires a non-negative timeout")
	}
	if conf.MaxRetries < 0 {
		return nil, errors.New("openinference node requires a non-negative max_retries")
	}
	if conf.RetryBackoffMs < 0 {
		return nil, errors.New("openinference node requires a non-negative retry_backoff_ms")
	}
	for key, value := range conf.Params {
		if _, err := inferParameter(value); err != nil {
			return nil, fmt.Errorf("openinference node: params.%s: %w", key, err)
		}
	}
	if err := conf.CircuitBreaker.Validate(); err != nil {
		return nil, errors.New("openinference node: " + err.Error())
	}
	conf.applyDefaults()
	if conf.Protocol != "grpc" && conf.Protocol != "rest" {
		return nil, errors.New("openinference node protocol must be \"grpc\" or \"rest\"")
	}

	// Validate input tensors
	if len(conf.InputTensorSpec) == 0 {
		return nil, errors.New("input tensor cannot be empty")
	}
	for _, tensorSpec := range conf.InputTensorSpec {
		if tensorSpec.DataType == "" {
			return nil, errors.New("input tensor spec requires a datatype")
		}
		if len(tensorSpec.Shape) == 0 {
			return nil, errors.New("input tensor spec requires a shape")
		}
	}

	// Output tensors: optional, and not used to read the response, whose
	// outputs are all returned. An entry that is given is still checked.
	for _, tensorSpec := range conf.OutputTensorSpec {
		if tensorSpec.DataType == "" {
			return nil, errors.New("output tensor spec requires a datatype")
		}
		if len(tensorSpec.Shape) == 0 {
			return nil, errors.New("output tensor spec requires a shape")
		}
	}

	// Validate and compile templates
	for _, templateSpec := range conf.InputTemplates {
		if templateSpec.Name == "" {
			return nil, errors.New("input template spec requires a name")
		}
		if templateSpec.Template == "" {
			return nil, errors.New("input template spec requires a template")
		}
	}
	if err := conf.setInputTemplates(conf.InputTemplates); err != nil {
		return nil, err
	}
	if err := conf.setOutputTemplate(conf.OutputTemplate); err != nil {
		return nil, err
	}
	if err := conf.compileExpressions(); err != nil {
		return nil, err
	}
	return conf, nil
}

// compileExpressions validates and compiles input_exprs and output_expr.
func (conf *Configuration) compileExpressions() error {
	if len(conf.InputExprs) > 0 {
		conf.inputExprMap = make(map[string]*expr.Program, len(conf.InputExprs))
	}
	for _, spec := range conf.InputExprs {
		if spec.Name == "" {
			return errors.New("input expression spec requires a name")
		}
		if !slices.ContainsFunc(conf.InputTensorSpec, func(t TensorSpec) bool { return t.Name == spec.Name }) {
			return fmt.Errorf("input expression %q does not name a tensor of input_tensor_spec", spec.Name)
		}
		if _, dup := conf.inputExprMap[spec.Name]; dup {
			return fmt.Errorf("input tensor %q has more than one expression", spec.Name)
		}
		if slices.ContainsFunc(conf.InputTemplates, func(t InputTemplateSpec) bool { return t.Name == spec.Name }) {
			return fmt.Errorf("input tensor %q has both a template and an expression: set one", spec.Name)
		}
		program, err := expr.Compile(spec.Expr)
		if err != nil {
			return fmt.Errorf("input expression %q: %w", spec.Name, err)
		}
		conf.inputExprMap[spec.Name] = program
	}
	if conf.OutputExpr != "" {
		if conf.OutputTemplate != "" {
			return errors.New("openinference node has both output_template and output_expr: set one")
		}
		program, err := expr.Compile(conf.OutputExpr)
		if err != nil {
			return fmt.Errorf("openinference node has invalid output_expr: %w", err)
		}
		conf.outputExpr = program
	}
	return nil
}

// resolveShape returns the tensor shape to send for elementCount elements.
//
// A fully specified shape is used as configured when it holds exactly
// elementCount elements. Wildcard dimensions (-1) are resolved: all but the
// last wildcard become 1 and the last one takes the remaining elements, so
// [-1, -1] yields [1, N] and [-1, 3, 224, 224] yields [1, 3, 224, 224].
// ok is false when the data does not fit the configured shape; the caller then
// falls back to the flat [1, N] shape.
func resolveShape(shape []int64, elementCount int64) (resolved []int64, ok bool) {
	if len(shape) == 0 || elementCount < 0 {
		return nil, false
	}
	fixed := int64(1)
	lastWildcard := -1
	for i, dim := range shape {
		switch {
		case dim == -1:
			lastWildcard = i
		case dim <= 0:
			return nil, false
		default:
			fixed *= dim
		}
	}
	resolved = make([]int64, len(shape))
	for i, dim := range shape {
		if dim == -1 {
			dim = 1
		}
		resolved[i] = dim
	}
	if lastWildcard < 0 {
		return resolved, fixed == elementCount
	}
	if elementCount%fixed != 0 {
		return nil, false
	}
	resolved[lastWildcard] = elementCount / fixed
	return resolved, true
}

// setInputTemplate compiles the input tensor specification template
func (conf *Configuration) setInputTemplates(inputTemplates []InputTemplateSpec) error {
	if len(inputTemplates) > 0 && conf.inputTemplateObjMap == nil {
		conf.inputTemplateObjMap = make(map[string]*template.Template)
	}
	for _, inputTemplate := range inputTemplates {
		if inputTemplate.Template != "" {
			tmpl, err := util.BuildTemplate(inputTemplate.Template, inputTemplate.Name)
			if err != nil {
				return err
			}
			conf.inputTemplateObjMap[inputTemplate.Name] = tmpl
		}
	}
	return nil
}

// setOutputTemplate compiles the output tensor specification template
func (conf *Configuration) setOutputTemplate(templateStr string) error {
	if templateStr != "" {
		tmpl, err := util.BuildTemplate(templateStr, "outputTensorSpec")
		if err != nil {
			return err
		}
		conf.outputTemplateObj = tmpl
	}
	return nil
}
