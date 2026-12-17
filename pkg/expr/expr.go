// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package expr evaluates CEL expressions over events.
//
// An expression is compiled once, when the graph is loaded, and evaluated for
// every event. Compiled programs are safe for concurrent use. Evaluation is
// bounded: an expression always terminates, stops when the context of the
// event ends, and fails when it exceeds the cost limit.
package expr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/ext"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// DefaultCostLimit is the evaluation cost an expression may reach before it
// is stopped. Cost is CEL's measure of the work an evaluation does: roughly
// one unit per operation and per element visited.
const DefaultCostLimit uint64 = 1_000_000

// interruptCheckFrequency is how many comprehension iterations pass between
// two checks of the event's context.
const interruptCheckFrequency = 100

// costLimit is the limit given to programs compiled from now on.
var costLimit atomic.Uint64

func init() {
	costLimit.Store(DefaultCostLimit)
}

// SetCostLimit sets the cost limit of the expressions compiled after the
// call; 0 restores the default. The limit is process-wide: the application
// sets it from the graph before compiling the graph's expressions.
func SetCostLimit(limit uint64) {
	if limit == 0 {
		limit = DefaultCostLimit
	}
	costLimit.Store(limit)
}

// CostLimit returns the cost limit given to newly compiled expressions.
func CostLimit() uint64 {
	return costLimit.Load()
}

// Names of the variables an expression can use.
const (
	VarBody        = "body"
	VarHeaders     = "headers"
	VarFields      = "fields"
	VarStatus      = "status"
	VarContentType = "content_type"
	VarID          = "id"
	VarOrigin      = "origin"
	VarParts       = "parts"
	VarResults     = "results"
)

// scope selects the variables an expression may use.
type scope int

const (
	// eventScope: the expression is evaluated over one event.
	eventScope scope = iota
	// mergeScope: the expression merges the results of ensemble branches.
	mergeScope
)

var (
	envOnce sync.Once
	envs    map[scope]*cel.Env
	envErr  error
)

// environment returns the CEL environment of a scope. Environments are built
// once and shared.
func environment(s scope) (*cel.Env, error) {
	envOnce.Do(func() {
		opts := []cel.EnvOption{
			cel.OptionalTypes(),
			// JSON numbers are doubles: without this, body.count > 1 would
			// be a type error.
			cel.CrossTypeNumericComparisons(true),
			ext.Strings(),
			ext.Encoders(),
			ext.Math(),
			ext.Lists(),
			ext.Sets(),
			ext.Bindings(),
			ext.TwoVarComprehensions(),
			cel.Variable(VarID, cel.StringType),
			cel.Variable(VarOrigin, cel.MapType(cel.StringType, cel.DynType)),
		}
		opts = append(opts, functions()...)
		opts = append(opts, partFunctions()...)
		opts = append(opts, mediaFunctions()...)
		base, err := cel.NewEnv(opts...)
		if err != nil {
			envErr = err
			return
		}
		event, err := base.Extend(
			cel.Variable(VarBody, cel.DynType),
			cel.Variable(VarHeaders, cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable(VarFields, cel.MapType(cel.StringType, cel.StringType)),
			cel.Variable(VarStatus, cel.IntType),
			cel.Variable(VarContentType, cel.StringType),
			cel.Variable(VarParts, cel.MapType(cel.StringType, cel.DynType)),
		)
		if err != nil {
			envErr = err
			return
		}
		merge, err := base.Extend(
			cel.Variable(VarResults, cel.ListType(cel.DynType)),
		)
		if err != nil {
			envErr = err
			return
		}
		envs = map[scope]*cel.Env{eventScope: event, mergeScope: merge}
	})
	if envErr != nil {
		return nil, fmt.Errorf("expression environment: %w", envErr)
	}
	return envs[s], nil
}

// Program is a compiled expression. It is immutable and safe for concurrent
// use.
type Program struct {
	source  string
	program cel.Program
	limit   uint64
}

// Compile compiles an expression evaluated over one event (see EventVars for
// its variables). The expression may produce a value of any type.
func Compile(source string) (*Program, error) {
	return compile(source, eventScope, false)
}

// CompileCondition compiles an expression evaluated over one event that must
// produce a boolean.
func CompileCondition(source string) (*Program, error) {
	return compile(source, eventScope, true)
}

// CompileMerge compiles an expression that merges the results of the branches
// of an ensemble (see MergeVars for its variables).
func CompileMerge(source string) (*Program, error) {
	return compile(source, mergeScope, false)
}

func compile(source string, s scope, condition bool) (*Program, error) {
	if strings.TrimSpace(source) == "" {
		return nil, errors.New("the expression is empty")
	}
	env, err := environment(s)
	if err != nil {
		return nil, err
	}
	ast, issues := env.Compile(source)
	if issues != nil && issues.Err() != nil {
		return nil, fmt.Errorf("invalid expression: %w", issues.Err())
	}
	if condition {
		// A dynamically typed result (body.flag) is checked when evaluated.
		if out := ast.OutputType(); !out.IsExactType(cel.BoolType) && !out.IsExactType(cel.DynType) {
			return nil, fmt.Errorf("invalid expression: a condition must produce a boolean, this one produces %s", out)
		}
	}
	limit := CostLimit()
	options := []cel.ProgramOption{
		cel.EvalOptions(cel.OptOptimize),
		cel.CostLimit(limit),
		cel.InterruptCheckFrequency(interruptCheckFrequency),
	}
	options = append(options, functionCosts()...)
	options = append(options, cel.CostTrackerOptions(partFunctionCosts()...))
	options = append(options, cel.CostTrackerOptions(mediaFunctionCosts()...))
	program, err := env.Program(ast, options...)
	if err != nil {
		return nil, fmt.Errorf("invalid expression: %w", err)
	}
	return &Program{source: source, program: program, limit: limit}, nil
}

// Source returns the text of the expression.
func (p *Program) Source() string {
	return p.source
}

// Error is the failure of the evaluation of an expression.
type Error struct {
	// Source is the text of the expression.
	Source string
	// Err is what went wrong.
	Err error
}

func (e *Error) Error() string {
	return fmt.Sprintf("expression failed: %v (expression: %s)", e.Err, abbreviate(e.Source))
}

func (e *Error) Unwrap() error {
	return e.Err
}

// abbreviate shortens an expression for an error message.
func abbreviate(source string) string {
	const limit = 120
	source = strings.Join(strings.Fields(source), " ")
	if len(source) > limit {
		return source[:limit] + "..."
	}
	return source
}

// StatusClientClosedRequest is the status of an event whose processing was
// abandoned because its context was cancelled (the caller went away, or the
// application is stopping): 499, as nginx reports a closed request. Nothing
// was wrong with the event.
const StatusClientClosedRequest = 499

// Status returns the status of the error event that reports err, the failure
// of an evaluation: 504 when the event's deadline passed while evaluating,
// 499 when its context was cancelled, and otherwise 422 - the event could not
// be processed as the graph asks.
func Status(err error) int {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout
	case errors.Is(err, context.Canceled):
		return StatusClientClosedRequest
	}
	return http.StatusUnprocessableEntity
}

// eval evaluates the program and returns the CEL value it produces, with
// what remains of the cost limit for converting it (see budget).
func (p *Program) eval(ctx context.Context, vars map[string]any) (ref.Val, *budget, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	out, details, err := p.program.ContextEval(ctx, vars)
	if err != nil {
		if strings.Contains(err.Error(), "cost limit exceeded") {
			err = fmt.Errorf("the cost limit of %d was exceeded", p.limit)
		}
		return nil, nil, &Error{Source: p.source, Err: err}
	}
	if types.IsError(out) {
		return nil, nil, &Error{Source: p.source, Err: fmt.Errorf("%v", out)}
	}
	if types.IsUnknown(out) {
		return nil, nil, &Error{Source: p.source, Err: errors.New("the result is unknown")}
	}
	remaining := &budget{remaining: p.limit, limit: p.limit}
	if spent := details.ActualCost(); spent != nil {
		if *spent >= p.limit {
			remaining.remaining = 0
		} else {
			remaining.remaining -= *spent
		}
	}
	return out, remaining, nil
}

// Eval evaluates the program and returns its result as a Go value: nil, bool,
// int64, uint64, float64, string, []byte, []any or map[string]any. A result
// that is a typed part (an image, a tensor, ...) is returned as that
// streams.Part; inside a list or a map a part is what it is in a JSON result
// (see EvalBody).
func (p *Program) Eval(ctx context.Context, vars map[string]any) (any, error) {
	out, remaining, err := p.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	part, ok, err := resultPart(out, remaining)
	if err != nil {
		return nil, &Error{Source: p.source, Err: err}
	}
	if ok {
		return part, nil
	}
	native, err := toNative(out, remaining)
	if err != nil {
		return nil, &Error{Source: p.source, Err: err}
	}
	return native, nil
}

// EvalValue evaluates the program and returns its result as Go values, as
// Eval does, except that typed parts are left as the streams.Part they are,
// wherever they are in the result: an image inside a map or a list is an
// image, not the base64 string a JSON result would hold. A list of parts is a
// []any of parts. This is for a node that decides itself how to send each
// kind of value.
func (p *Program) EvalValue(ctx context.Context, vars map[string]any) (any, error) {
	out, remaining, err := p.eval(ctx, vars)
	if err != nil {
		return nil, err
	}
	native, err := convertNative(out, remaining, true)
	if err != nil {
		return nil, &Error{Source: p.source, Err: err}
	}
	return native, nil
}

// EvalBool evaluates a condition.
func (p *Program) EvalBool(ctx context.Context, vars map[string]any) (bool, error) {
	out, _, err := p.eval(ctx, vars)
	if err != nil {
		return false, err
	}
	result, ok := out.(types.Bool)
	if !ok {
		return false, &Error{Source: p.source, Err: fmt.Errorf("a condition must produce a boolean, got %s", out.Type().TypeName())}
	}
	return bool(result), nil
}

// EvalBody evaluates the program and returns its result as the body of an
// event, with the content type of that body:
//
//   - bytes are the body as they are, and the content type is empty: the
//     expression does not say what the bytes are;
//   - a string is the body as text ("text/plain");
//   - a typed part (an image, an audio buffer, a tensor) is its serialized
//     form, with its content type;
//   - anything else (a map, a list, a number, a boolean, null) is encoded as
//     JSON ("application/json"). Inside it bytes are a base64 string, as is
//     an image or an audio buffer; a tensor is its Open Inference JSON
//     object.
func (p *Program) EvalBody(ctx context.Context, vars map[string]any) (body []byte, contentType string, err error) {
	out, remaining, err := p.eval(ctx, vars)
	if err != nil {
		return nil, "", err
	}
	body, contentType, err = toBody(out, remaining)
	if err != nil {
		return nil, "", &Error{Source: p.source, Err: err}
	}
	return body, contentType, nil
}

// Result is what an expression that produces the content of an event
// produced: a typed part, or a body with its content type (see EvalBody).
type Result struct {
	// Part is the result when it is a typed part; Body is then nil. Using
	// the part as it is, instead of its serialized form, spares the
	// serialization when the next node does not need it.
	Part streams.Part
	// Body and ContentType are the result otherwise.
	Body        []byte
	ContentType string
}

// EvalResult evaluates the program and returns its result as the content of
// an event.
func (p *Program) EvalResult(ctx context.Context, vars map[string]any) (Result, error) {
	out, remaining, err := p.eval(ctx, vars)
	if err != nil {
		return Result{}, err
	}
	part, ok, err := resultPart(out, remaining)
	if err != nil {
		return Result{}, &Error{Source: p.source, Err: err}
	}
	if ok {
		return Result{Part: part}, nil
	}
	body, contentType, err := toBody(out, remaining)
	if err != nil {
		return Result{}, &Error{Source: p.source, Err: err}
	}
	return Result{Body: body, ContentType: contentType}, nil
}

// EvalString evaluates the program and returns its result as text: a string
// as it is, any other scalar in its usual notation. Lists, maps and null are
// errors.
func (p *Program) EvalString(ctx context.Context, vars map[string]any) (string, error) {
	out, _, err := p.eval(ctx, vars)
	if err != nil {
		return "", err
	}
	text, err := toText(out)
	if err != nil {
		return "", &Error{Source: p.source, Err: err}
	}
	return text, nil
}
