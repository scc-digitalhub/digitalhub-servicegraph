// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/resilience"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

const (
	defaultOperation     = "chat"
	defaultTimeout       = 60 // seconds
	defaultMaxMediaItems = 16
	defaultBackoffMs     = 100
)

// Values of the output setting.
const (
	outputResponse = "response"
	outputText     = "text"
	outputJSON     = "json"
	outputTensor   = "tensor"
)

// defaultRetryOn adds 429 to the statuses the HTTP node retries: a service
// that limits its rate is working, and says when to come back.
var defaultRetryOn = []int{429, 500, 502, 503, 504}

// replyKind is the form of the answer of an operation.
type replyKind int

const (
	// replyJSON: a JSON document.
	replyJSON replyKind = iota
	// replyTranscript: a JSON document with the text, or the text itself
	// when the request asked for it (response_format text, srt, vtt).
	replyTranscript
	// replyAudio: an audio file.
	replyAudio
)

// operation describes one operation of the API: where it is, what a request
// must have, how it is sent, and what its answer is.
type operation struct {
	path     string
	required []string
	// messages: the operation takes chat messages, in the field
	// messagesField of the request; parts says how their content is
	// written.
	messages      bool
	messagesField string
	parts         partStyle
	// form: the request is a multipart form (an upload), not JSON.
	form  bool
	reply replyKind
	// text returns the text of a JSON answer, and whether there is one. Nil
	// for an operation whose answer is not text.
	text func(doc map[string]any) (string, bool)
	// generated: the text is written by a model, and may hold the JSON a
	// request asked for (output: json).
	generated bool
	// streams: the answer can be streamed (stream: true).
	streams bool
	// span is the gen_ai.operation.name of the OpenTelemetry conventions.
	span string
}

// operations are the operations of the API this node calls.
var operations = map[string]operation{
	"chat":             {path: "/chat/completions", required: []string{"model", "messages"}, messages: true, messagesField: "messages", parts: chatParts, text: chatText, generated: true, streams: true, span: "chat"},
	"responses":        {path: "/responses", required: []string{"model", "input"}, messages: true, messagesField: "input", parts: responsesParts, text: responsesText, generated: true, span: "responses"},
	"completion":       {path: "/completions", required: []string{"model", "prompt"}, text: completionText, generated: true, streams: true, span: "text_completion"},
	"embeddings":       {path: "/embeddings", required: []string{"model", "input"}, span: "embeddings"},
	"moderation":       {path: "/moderations", required: []string{"input"}, span: "moderation"},
	"rerank":           {path: "/rerank", required: []string{"model", "query", "documents"}, span: "rerank"},
	"image_generation": {path: "/images/generations", required: []string{"prompt"}, span: "image_generation"},
	"transcription":    {path: "/audio/transcriptions", required: []string{"model", "file"}, form: true, reply: replyTranscript, text: transcriptText, span: "transcription"},
	"translation":      {path: "/audio/translations", required: []string{"model", "file"}, form: true, reply: replyTranscript, text: transcriptText, span: "translation"},
	"speech":           {path: "/audio/speech", required: []string{"model", "input", "voice"}, reply: replyAudio, span: "speech"},
}

func operationNames() []string {
	names := make([]string, 0, len(operations))
	for name := range operations {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Configuration is the spec of an openai node.
type Configuration struct {
	// BaseURL is the address of the API up to and including its version:
	// "https://api.openai.com/v1", "http://vllm:8000/v1".
	BaseURL string `json:"base_url"`
	// Operation is what is called: chat (default), responses, completion,
	// embeddings, moderation, rerank, image_generation, transcription,
	// translation, speech.
	Operation string `json:"operation,omitempty"`
	// Path replaces the path of the operation, appended to BaseURL.
	Path string `json:"path,omitempty"`
	// APIKey is sent as "Authorization: Bearer <key>". Empty: not sent.
	APIKey string `json:"api_key,omitempty"`
	// Model sets the model field of every request.
	Model string `json:"model,omitempty"`
	// Params are fields of the request, as they are.
	Params map[string]any `json:"params,omitempty"`
	// ParamExprs are fields of the request computed from the event.
	ParamExprs map[string]string `json:"param_exprs,omitempty"`
	// Messages are the messages of a chat request (see messageSpec).
	Messages []any `json:"messages,omitempty"`
	// InputExpr gives the whole request, as a map.
	InputExpr string `json:"input_expr,omitempty"`
	// ImageDetail is the detail of the image parts the node builds: auto,
	// low or high. Empty: not sent.
	ImageDetail string `json:"image_detail,omitempty"`
	// MaxMediaItems is the largest number of images and audio items in one
	// request (default 16).
	MaxMediaItems int `json:"max_media_items,omitempty"`
	// Stream asks for the answer as a stream, which the node assembles into
	// the document the service gives without one. Timeout is then the time
	// allowed between two pieces of the answer. chat and completion only.
	Stream bool `json:"stream,omitempty"`
	// Output says what the result is: response (default), text, json, or
	// tensor (embeddings only).
	Output string `json:"output,omitempty"`
	// TensorName is the name of the tensor of output: tensor (default
	// "embeddings").
	TensorName string `json:"tensor_name,omitempty"`
	// MaxTokensPerMinute, when set, refuses the events of the node (429)
	// while the service has reported that many tokens, input and output, in
	// the last minute.
	MaxTokensPerMinute int64 `json:"max_tokens_per_minute,omitempty"`
	// OutputExpr is an expression over the result that produces the content
	// of the resulting event.
	OutputExpr string `json:"output_expr,omitempty"`
	// OutputPart stores the result as the named part of that name, and
	// leaves the content of the event as it is.
	OutputPart string `json:"output_part,omitempty"`
	// Headers are sent with every request.
	Headers map[string]string `json:"headers,omitempty"`
	// Query holds query parameters of every request.
	Query map[string]string `json:"query,omitempty"`
	// ForwardHeaders lists the headers of the original request sent to the
	// service. Omitted: none (unlike the HTTP node).
	ForwardHeaders *[]string `json:"forward_headers,omitempty"`
	NumInstances   int       `json:"num_instances,omitempty"`
	// Timeout is the time allowed for one attempt, in seconds (default 60).
	Timeout        int                       `json:"timeout,omitempty"`
	MaxRetries     int                       `json:"max_retries,omitempty"`
	RetryOn        []int                     `json:"retry_on,omitempty"`
	RetryBackoffMs int                       `json:"retry_backoff_ms,omitempty"`
	CircuitBreaker *resilience.BreakerConfig `json:"circuit_breaker,omitempty"`

	op         operation
	endpoint   string
	forwarding util.HeaderForwarding
	inputExpr  *expr.Program
	paramExprs []namedProgram
	messages   []messageSpec
	outputExpr *expr.Program
}

type namedProgram struct {
	name    string
	program *expr.Program
}

// messageSpec is one entry of messages: a message written as a role and its
// content, or an expression that gives messages.
type messageSpec struct {
	// expr gives one message (a map) or a list of them.
	expr *expr.Program
	role string
	// text is the content when it was written as a string.
	text     string
	isString bool
	entries  []contentEntry
}

// contentEntry is an element of the content of a message: literal text, or
// an expression whose value is sent according to its type.
type contentEntry struct {
	text string
	expr *expr.Program
}

// parseConfiguration is the single entry point turning a node spec into a
// Configuration: decode (strict), apply defaults, check, compile the
// expressions. Validate and the factory both use it, so they agree.
func parseConfiguration(spec map[string]any) (*Configuration, error) {
	conf := &Configuration{}
	if err := util.Convert(spec, conf); err != nil {
		return nil, err
	}
	if err := conf.check(); err != nil {
		return nil, fmt.Errorf("openai node: %w", err)
	}
	return conf, nil
}

func (conf *Configuration) check() error {
	if conf.Operation == "" {
		conf.Operation = defaultOperation
	}
	op, known := operations[conf.Operation]
	if !known {
		return fmt.Errorf("unknown operation %q: one of %s", conf.Operation, strings.Join(operationNames(), ", "))
	}
	conf.op = op

	if err := conf.checkEndpoint(); err != nil {
		return err
	}
	// The placeholder of a variable that was not set would be sent as the
	// key. (The text is not quoted: it is a secret, or a part of one.)
	if strings.Contains(conf.APIKey, "${") {
		return errors.New("api_key holds a ${...} placeholder: the environment variable is not set")
	}

	switch conf.Output {
	case "":
		conf.Output = outputResponse
	case outputResponse:
	case outputText:
		if op.text == nil {
			return fmt.Errorf("output %q: the answer of operation %q is not text; use output: response", conf.Output, conf.Operation)
		}
	case outputJSON:
		if !op.generated {
			return fmt.Errorf("output %q: the answer of operation %q is not written by a model; use output: response or text", conf.Output, conf.Operation)
		}
	case outputTensor:
		if conf.Operation != "embeddings" {
			return fmt.Errorf("output %q: only the embeddings operation gives a tensor", conf.Output)
		}
		if conf.TensorName == "" {
			conf.TensorName = "embeddings"
		}
	default:
		return fmt.Errorf("output must be %q, %q, %q or %q", outputResponse, outputText, outputJSON, outputTensor)
	}
	if conf.TensorName != "" && conf.Output != outputTensor {
		return errors.New("tensor_name is the name of the tensor of output: tensor")
	}
	if conf.MaxTokensPerMinute < 0 {
		return errors.New("max_tokens_per_minute must not be negative")
	}
	if conf.Stream && !op.streams {
		return fmt.Errorf("stream: the answer of operation %q is not streamed by this node; only chat and completion are", conf.Operation)
	}
	switch conf.ImageDetail {
	case "", "auto", "low", "high":
	default:
		return errors.New(`image_detail must be "auto", "low" or "high"`)
	}
	if conf.MaxMediaItems < 0 {
		return errors.New("max_media_items must not be negative")
	}
	if conf.MaxMediaItems == 0 {
		conf.MaxMediaItems = defaultMaxMediaItems
	}
	if conf.NumInstances < 0 {
		return errors.New("num_instances must not be negative")
	}
	if conf.NumInstances == 0 {
		conf.NumInstances = 1
	}
	if conf.Timeout < 0 {
		return errors.New("timeout must not be negative")
	}
	if conf.Timeout == 0 {
		conf.Timeout = defaultTimeout
	}
	if conf.MaxRetries < 0 {
		return errors.New("max_retries must not be negative")
	}
	if conf.RetryBackoffMs < 0 {
		return errors.New("retry_backoff_ms must not be negative")
	}
	if conf.RetryBackoffMs == 0 {
		conf.RetryBackoffMs = defaultBackoffMs
	}
	if conf.RetryOn == nil {
		conf.RetryOn = slices.Clone(defaultRetryOn)
	}
	if err := conf.CircuitBreaker.Validate(); err != nil {
		return err
	}
	forward := conf.ForwardHeaders
	if forward == nil {
		forward = &[]string{} // none
	}
	conf.forwarding = util.NewHeaderForwarding(forward)

	if err := conf.checkFields(); err != nil {
		return err
	}
	return conf.compile()
}

// checkEndpoint checks base_url and path, and computes the address of the
// operation, with the configured query parameters.
func (conf *Configuration) checkEndpoint() error {
	if strings.TrimSpace(conf.BaseURL) == "" {
		return errors.New("base_url is required")
	}
	base, err := url.Parse(conf.BaseURL)
	if err != nil {
		return fmt.Errorf("invalid base_url: %w", err)
	}
	if (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" {
		return fmt.Errorf("base_url must be an http or https address, got %q", conf.BaseURL)
	}
	path := conf.op.path
	if conf.Path != "" {
		if !strings.HasPrefix(conf.Path, "/") {
			return errors.New(`path must start with "/"`)
		}
		path = conf.Path
	}
	endpoint := *base
	endpoint.Path = strings.TrimRight(base.Path, "/") + path
	endpoint.RawPath = ""
	if len(conf.Query) > 0 {
		query := endpoint.Query()
		for name, value := range conf.Query {
			query.Set(name, value)
		}
		endpoint.RawQuery = query.Encode()
	}
	conf.endpoint = endpoint.String()
	return nil
}

// checkFields refuses a field of the request given in more than one place,
// what the node decides itself, and an operation whose required fields are
// given nowhere.
func (conf *Configuration) checkFields() error {
	for _, name := range []string{"stream", "stream_options"} {
		_, inParams := conf.Params[name]
		_, inExprs := conf.ParamExprs[name]
		if inParams || inExprs {
			return fmt.Errorf("%q cannot be set in params or param_exprs: use the stream setting of the node", name)
		}
	}
	for name := range conf.ParamExprs {
		if _, both := conf.Params[name]; both {
			return fmt.Errorf("%q is in both params and param_exprs: set it in one", name)
		}
	}
	_, modelParam := conf.Params["model"]
	_, modelExpr := conf.ParamExprs["model"]
	if conf.Model != "" && (modelParam || modelExpr) {
		return errors.New(`"model" is set both as model and in params or param_exprs: set it in one`)
	}
	if len(conf.Messages) > 0 {
		if !conf.op.messages {
			return fmt.Errorf("messages: operation %q takes no messages", conf.Operation)
		}
		field := conf.op.messagesField
		_, inParams := conf.Params[field]
		_, inExprs := conf.ParamExprs[field]
		if inParams || inExprs {
			return fmt.Errorf("%q is set both by messages and in params or param_exprs: set it in one", field)
		}
	}
	if conf.InputExpr != "" {
		// The request comes with the event: its fields are only known then.
		return nil
	}
	for _, field := range conf.op.required {
		if !conf.gives(field) {
			return fmt.Errorf("operation %q needs %q: set it in %s", conf.Operation, field, conf.whereToSet(field))
		}
	}
	return nil
}

// gives reports whether the configuration gives the named field of the
// request.
func (conf *Configuration) gives(field string) bool {
	if _, ok := conf.Params[field]; ok {
		return true
	}
	if _, ok := conf.ParamExprs[field]; ok {
		return true
	}
	if field == "model" {
		return conf.Model != ""
	}
	return field == conf.op.messagesField && len(conf.Messages) > 0
}

func (conf *Configuration) whereToSet(field string) string {
	switch {
	case field == "model":
		return "model"
	case field == conf.op.messagesField:
		return "messages"
	}
	return "params or param_exprs"
}

// compile compiles the expressions of the configuration.
func (conf *Configuration) compile() error {
	var err error
	if conf.InputExpr != "" {
		if conf.inputExpr, err = expr.Compile(conf.InputExpr); err != nil {
			return fmt.Errorf("invalid input_expr: %w", err)
		}
	}
	names := make([]string, 0, len(conf.ParamExprs))
	for name := range conf.ParamExprs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		program, err := expr.Compile(conf.ParamExprs[name])
		if err != nil {
			return fmt.Errorf("invalid param_exprs.%s: %w", name, err)
		}
		conf.paramExprs = append(conf.paramExprs, namedProgram{name: name, program: program})
	}
	for i, raw := range conf.Messages {
		message, err := parseMessage(raw)
		if err != nil {
			return fmt.Errorf("messages[%d]: %w", i, err)
		}
		conf.messages = append(conf.messages, message)
	}
	if conf.OutputExpr != "" {
		if conf.outputExpr, err = expr.Compile(conf.OutputExpr); err != nil {
			return fmt.Errorf("invalid output_expr: %w", err)
		}
	}
	return nil
}

// parseMessage reads one entry of messages: {role, content} or {expr}.
func parseMessage(raw any) (messageSpec, error) {
	entry, ok := raw.(map[string]any)
	if !ok {
		return messageSpec{}, errors.New("a message is a map: role and content, or expr")
	}
	if source, ok := entry["expr"]; ok {
		if len(entry) != 1 {
			return messageSpec{}, errors.New("a message given by expr has no other key")
		}
		text, ok := source.(string)
		if !ok {
			return messageSpec{}, errors.New("expr must be a string")
		}
		program, err := expr.Compile(text)
		if err != nil {
			return messageSpec{}, fmt.Errorf("invalid expr: %w", err)
		}
		return messageSpec{expr: program}, nil
	}
	for key := range entry {
		if key != "role" && key != "content" {
			return messageSpec{}, fmt.Errorf("unknown key %q: a message has role and content, or expr", key)
		}
	}
	role, _ := entry["role"].(string)
	if strings.TrimSpace(role) == "" {
		return messageSpec{}, errors.New("role is required")
	}
	message := messageSpec{role: role}
	switch content := entry["content"].(type) {
	case string:
		message.text, message.isString = content, true
	case []any:
		if len(content) == 0 {
			return messageSpec{}, errors.New("content is empty")
		}
		for i, element := range content {
			part, err := parseContentEntry(element)
			if err != nil {
				return messageSpec{}, fmt.Errorf("content[%d]: %w", i, err)
			}
			message.entries = append(message.entries, part)
		}
	case nil:
		return messageSpec{}, errors.New("content is required")
	default:
		return messageSpec{}, errors.New("content is a string or a list of entries with text or expr")
	}
	return message, nil
}

// parseContentEntry reads an element of the content of a message: {text} or
// {expr}.
func parseContentEntry(raw any) (contentEntry, error) {
	entry, ok := raw.(map[string]any)
	if !ok || len(entry) != 1 {
		return contentEntry{}, errors.New("an entry is a map with one key: text or expr")
	}
	if text, ok := entry["text"]; ok {
		value, ok := text.(string)
		if !ok {
			return contentEntry{}, errors.New("text must be a string")
		}
		return contentEntry{text: value}, nil
	}
	if source, ok := entry["expr"]; ok {
		text, ok := source.(string)
		if !ok {
			return contentEntry{}, errors.New("expr must be a string")
		}
		program, err := expr.Compile(text)
		if err != nil {
			return contentEntry{}, fmt.Errorf("invalid expr: %w", err)
		}
		return contentEntry{expr: program}, nil
	}
	for key := range entry {
		return contentEntry{}, fmt.Errorf("unknown key %q: an entry has text or expr", key)
	}
	return contentEntry{}, nil
}
