// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// statusError is a failure of the processing of an event with the status of
// the error event that reports it.
type statusError struct {
	status int
	err    error
}

func (e *statusError) Error() string { return e.err.Error() }
func (e *statusError) Unwrap() error { return e.err }

// unprocessable is the failure of an event that does not hold what the
// request needs: 422.
func unprocessable(format string, args ...any) error {
	return &statusError{status: http.StatusUnprocessableEntity, err: fmt.Errorf(format, args...)}
}

// exprFailure is the failure of an expression: 422, or 504 and 499 when the
// event ran out of time or was abandoned (see expr.Status).
func exprFailure(where string, err error) error {
	return &statusError{status: expr.Status(err), err: fmt.Errorf("%s: %w", where, err)}
}

// statusOf returns the status of the error event for err.
func statusOf(err error) int {
	var failure *statusError
	if errors.As(err, &failure) {
		return failure.status
	}
	return http.StatusInternalServerError
}

// requestBuilder builds the request of one event.
type requestBuilder struct {
	conf *Configuration
	ctx  context.Context
	vars map[string]any
	// media counts the images and audio items of the request.
	media int
}

// buildRequest returns the request for the event, as a JSON document, and
// the request as a map (for the span). The fields come in layers; a later
// layer replaces a field an earlier one set:
//
//  1. input_expr: the whole request;
//  2. params, for the fields the request does not have yet;
//  3. param_exprs;
//  4. messages;
//  5. model.
func (conf *Configuration) buildRequest(ctx context.Context, ev streams.Event) ([]byte, map[string]any, error) {
	b := &requestBuilder{conf: conf, ctx: ctx, vars: expr.EventVars(ev)}
	request := map[string]any{}
	if conf.inputExpr != nil {
		value, err := conf.inputExpr.EvalValue(ctx, b.vars)
		if err != nil {
			return nil, nil, exprFailure("input_expr", err)
		}
		given, ok := value.(map[string]any)
		if !ok {
			return nil, nil, unprocessable("input_expr must give the request as a map, got %s", describe(value))
		}
		for name, field := range given {
			request[name] = field
		}
		// The caller's client expects a stream the graph cannot give: one
		// event is answered with one document.
		if stream, _ := request["stream"].(bool); stream {
			return nil, nil, &statusError{status: http.StatusBadRequest,
				err: errors.New("the request asks for a streamed answer, which this graph does not give: send it with \"stream\": false")}
		}
	}
	for name, value := range conf.Params {
		if _, set := request[name]; !set {
			request[name] = value
		}
	}
	for _, field := range conf.paramExprs {
		value, err := field.program.EvalValue(ctx, b.vars)
		if err != nil {
			return nil, nil, exprFailure("param_exprs."+field.name, err)
		}
		request[field.name] = value
	}
	if len(conf.messages) > 0 {
		messages, err := b.messages()
		if err != nil {
			return nil, nil, err
		}
		request["messages"] = messages
	}
	if conf.Model != "" {
		request["model"] = conf.Model
	}

	if conf.op.messages {
		if messages, ok := request["messages"]; ok {
			converted, err := b.convertMessages(messages)
			if err != nil {
				return nil, nil, err
			}
			request["messages"] = converted
		}
	}
	for _, field := range conf.op.required {
		if value, ok := request[field]; !ok || value == nil {
			return nil, nil, unprocessable("the request has no %q", field)
		}
	}

	ready, err := jsonReady(request)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(ready); err != nil {
		return nil, nil, unprocessable("the request cannot be encoded as JSON: %v", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), request, nil
}

// messages builds the messages written in the spec.
func (b *requestBuilder) messages() ([]any, error) {
	out := make([]any, 0, len(b.conf.messages))
	for i, spec := range b.conf.messages {
		where := fmt.Sprintf("messages[%d]", i)
		if spec.expr != nil {
			value, err := spec.expr.EvalValue(b.ctx, b.vars)
			if err != nil {
				return nil, exprFailure(where, err)
			}
			switch v := value.(type) {
			case map[string]any:
				out = append(out, v)
			case []any:
				for j, message := range v {
					if _, ok := message.(map[string]any); !ok {
						return nil, unprocessable("%s: element %d is not a message (a map), but %s", where, j, describe(message))
					}
					out = append(out, message)
				}
			default:
				return nil, unprocessable("%s: the expression must give a message (a map) or a list of them, got %s", where, describe(value))
			}
			continue
		}
		if spec.isString {
			out = append(out, map[string]any{"role": spec.role, "content": spec.text})
			continue
		}
		var items []any
		for j, entry := range spec.entries {
			if entry.expr == nil {
				items = append(items, entry.text)
				continue
			}
			value, err := entry.expr.EvalValue(b.ctx, b.vars)
			if err != nil {
				return nil, exprFailure(fmt.Sprintf("%s.content[%d]", where, j), err)
			}
			items = appendFlat(items, value)
		}
		out = append(out, map[string]any{"role": spec.role, "content": joinText(items)})
	}
	return out, nil
}

// appendFlat appends value to items, and the elements of a list in its
// place.
func appendFlat(items []any, value any) []any {
	switch v := value.(type) {
	case []any:
		for _, element := range v {
			items = appendFlat(items, element)
		}
		return items
	case *payload.List:
		for _, element := range v.Items() {
			items = appendFlat(items, element)
		}
		return items
	}
	return append(items, value)
}

// joinText returns the content of a message: its texts joined by a line
// break when every item is text (some models take only a string), the items
// otherwise.
func joinText(items []any) any {
	texts := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok {
			return items
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}

// convertMessages converts the content of every message to what the API
// takes for it (see contentParts). A content that is a string is left as it
// is. The messages are copied: they may be values the event shares.
func (b *requestBuilder) convertMessages(value any) ([]any, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, unprocessable("messages must be a list, got %s", describe(value))
	}
	out := make([]any, len(list))
	for i, element := range list {
		message, ok := element.(map[string]any)
		if !ok {
			return nil, unprocessable("messages[%d] is not a message (a map), but %s", i, describe(element))
		}
		copied := make(map[string]any, len(message))
		for key, field := range message {
			copied[key] = field
		}
		if content, ok := message["content"]; ok && content != nil {
			if _, isText := content.(string); !isText {
				parts, err := b.contentParts(content, nil)
				if err != nil {
					return nil, unprocessable("messages[%d].content: %v", i, err)
				}
				copied["content"] = parts
			}
		}
		out[i] = copied
	}
	return out, nil
}

// contentParts appends to parts the content parts of the API for value:
//
//   - a string is a text part;
//   - an image (a part, or bytes that are a JPEG or a PNG) is an image part,
//     as a data URL;
//   - an audio buffer is an input_audio part, as a WAV file; bytes that are
//     a WAV or an MP3 file are one too, as they are;
//   - a list is its elements, each converted;
//   - a map is sent as it is: a content part written by hand.
//
// Anything else is an error.
func (b *requestBuilder) contentParts(value any, parts []any) ([]any, error) {
	switch v := value.(type) {
	case string:
		return append(parts, map[string]any{"type": "text", "text": v}), nil
	case map[string]any:
		return append(parts, v), nil
	case []any:
		var err error
		for _, element := range v {
			if parts, err = b.contentParts(element, parts); err != nil {
				return nil, err
			}
		}
		return parts, nil
	case *payload.List:
		var err error
		for _, element := range v.Items() {
			if parts, err = b.contentParts(element, parts); err != nil {
				return nil, err
			}
		}
		return parts, nil
	case *payload.Image:
		return b.imagePart(v, parts)
	case *payload.Audio:
		return b.audioPart(payload.WAV(v), "wav", parts)
	case *payload.Raw:
		data, _ := v.Bytes()
		if img := payload.AsImage(v); img != nil {
			return b.imagePart(img, parts)
		}
		if format := payload.AudioFormat(v.ContentType()); format != "" {
			return b.audioBytes(data, parts)
		}
		decoded, err := expr.DecodeBody(data, v.ContentType())
		if err != nil {
			return nil, err
		}
		if decoded == nil {
			return nil, errors.New("an element is empty (null)")
		}
		return b.contentParts(decoded, parts)
	case []byte:
		if sniffed := payload.SniffMedia(v); payload.IsImageType(sniffed) {
			return b.imagePart(payload.NewEncodedImage(v, sniffed), parts)
		}
		return b.audioBytes(v, parts)
	case nil:
		return nil, errors.New("a value is null: give text, an image, audio or a content part (a map)")
	}
	return nil, fmt.Errorf("%s has no form in a message: give text (string(...) for a number), an image, audio or a content part (a map)", describe(value))
}

func (b *requestBuilder) countMedia() error {
	b.media++
	if b.media > b.conf.MaxMediaItems {
		return fmt.Errorf("more than %d images and audio items in the request (max_media_items)", b.conf.MaxMediaItems)
	}
	return nil
}

func (b *requestBuilder) imagePart(img *payload.Image, parts []any) ([]any, error) {
	if err := b.countMedia(); err != nil {
		return nil, err
	}
	data, err := img.Bytes()
	if err != nil {
		return nil, fmt.Errorf("the image cannot be encoded: %w", err)
	}
	contentType := payload.MediaType(img.ContentType())
	if contentType == "" {
		contentType = payload.SniffMedia(data)
	}
	imageURL := map[string]any{"url": "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)}
	if b.conf.ImageDetail != "" {
		imageURL["detail"] = b.conf.ImageDetail
	}
	return append(parts, map[string]any{"type": "image_url", "image_url": imageURL}), nil
}

// audioBytes adds an audio file, which must be a WAV or an MP3 file: the
// formats the input_audio part takes.
func (b *requestBuilder) audioBytes(data []byte, parts []any) ([]any, error) {
	switch payload.SniffMedia(data) {
	case payload.ContentTypeWAV:
		return b.audioPart(data, "wav", parts)
	case payload.ContentTypeMP3:
		return b.audioPart(data, "mp3", parts)
	case "":
		return nil, errors.New("bytes that are neither an image (JPEG, PNG) nor audio (WAV, MP3)")
	default:
		return nil, fmt.Errorf("audio of type %s: a message takes WAV or MP3 audio, or an audio buffer", payload.SniffMedia(data))
	}
}

func (b *requestBuilder) audioPart(data []byte, format string, parts []any) ([]any, error) {
	if err := b.countMedia(); err != nil {
		return nil, err
	}
	return append(parts, map[string]any{
		"type":        "input_audio",
		"input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(data), "format": format},
	}), nil
}

// jsonReady returns value with the typed parts it holds replaced by their
// form in a JSON document, as in the result of an expression: an image, an
// audio buffer and bytes as base64 strings, a tensor as its JSON object. It
// returns new containers: value may be shared.
func jsonReady(value any) (any, error) {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, element := range v {
			converted, err := jsonReady(element)
			if err != nil {
				return nil, err
			}
			out[key] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, element := range v {
			converted, err := jsonReady(element)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	case *payload.Tensor, *payload.List:
		data, err := v.(streams.Part).Bytes()
		if err != nil {
			return nil, unprocessable("%v", err)
		}
		return json.RawMessage(data), nil
	case *payload.Raw:
		data, _ := v.Bytes()
		decoded, err := expr.DecodeBody(data, v.ContentType())
		if err != nil {
			return nil, unprocessable("%v", err)
		}
		return jsonReady(decoded)
	case streams.Part:
		data, err := v.Bytes()
		if err != nil {
			return nil, unprocessable("%v", err)
		}
		return data, nil
	}
	return value, nil
}

// describe names the kind of a value for an error message.
func describe(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case int64, uint64, float64:
		return "a number"
	case []byte:
		return "bytes"
	case []any:
		return "a list"
	case map[string]any:
		return "a map"
	case *payload.Image:
		return "an image"
	case *payload.Audio:
		return "an audio buffer"
	case *payload.Tensor:
		return "a tensor"
	case *payload.List:
		return "a list"
	case streams.Part:
		return "a value of type " + v.ContentType()
	}
	return fmt.Sprintf("a value of type %T", value)
}
