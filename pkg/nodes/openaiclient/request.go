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
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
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
	ev   streams.Event
	vars map[string]any
	// media counts the images and audio items of the request.
	media int
	// role is the role of the message whose content is being converted.
	role string
}

// buildRequest returns the request for the event, encoded (as a JSON
// document, or a multipart form for an operation that uploads a file) with
// its content type, and the request as a map (for the span). The fields
// come in layers; a later layer replaces a field an earlier one set:
//
//  1. input_expr: the whole request;
//  2. params, for the fields the request does not have yet;
//  3. param_exprs;
//  4. messages;
//  5. model.
func (conf *Configuration) buildRequest(ctx context.Context, ev streams.Event) (body []byte, contentType string, request map[string]any, err error) {
	request, err = conf.requestFields(ctx, ev)
	if err != nil {
		return nil, "", nil, err
	}
	if conf.op.form {
		b := &requestBuilder{conf: conf, ctx: ctx, ev: ev}
		parts, err := b.formParts(request)
		if err != nil {
			return nil, "", nil, err
		}
		body, contentType, err = util.EncodeMultipartForm(parts)
		if err != nil {
			return nil, "", nil, unprocessable("the form cannot be encoded: %v", err)
		}
		return body, contentType, request, nil
	}
	if conf.Stream {
		// The node asks for the stream, and for the usage at its end; the
		// caller's request, if any, did not ask for one (see requestFields).
		request["stream"] = true
		request["stream_options"] = map[string]any{"include_usage": true}
	}
	ready, err := jsonReady(request)
	if err != nil {
		return nil, "", nil, err
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(ready); err != nil {
		return nil, "", nil, unprocessable("the request cannot be encoded as JSON: %v", err)
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), payload.ContentTypeJSON, request, nil
}

// requestFields returns the fields of the request for the event, by layer
// (see buildRequest), with the messages converted to what the API takes.
func (conf *Configuration) requestFields(ctx context.Context, ev streams.Event) (map[string]any, error) {
	b := &requestBuilder{conf: conf, ctx: ctx, ev: ev, vars: expr.EventVars(ev)}
	request := map[string]any{}
	if conf.inputExpr != nil {
		value, err := conf.inputExpr.EvalValue(ctx, b.vars)
		if err != nil {
			return nil, exprFailure("input_expr", err)
		}
		given, ok := value.(map[string]any)
		if !ok {
			return nil, unprocessable("input_expr must give the request as a map, got %s", describe(value))
		}
		for name, field := range given {
			request[name] = field
		}
		// The caller's client expects a stream the graph cannot give: one
		// event is answered with one document.
		if asksForStream(request["stream"]) {
			return nil, &statusError{status: http.StatusBadRequest,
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
			return nil, exprFailure("param_exprs."+field.name, err)
		}
		request[field.name] = value
	}
	field := conf.op.messagesField
	if len(conf.messages) > 0 {
		messages, err := b.messages()
		if err != nil {
			return nil, err
		}
		request[field] = messages
	}
	if conf.Model != "" {
		request["model"] = conf.Model
	}

	if conf.op.messages {
		// The input of the Responses API may also be one string: a single
		// user message.
		if messages, ok := request[field]; ok {
			if _, isText := messages.(string); !isText {
				converted, err := b.convertMessages(messages)
				if err != nil {
					return nil, err
				}
				request[field] = converted
			}
		}
	}
	if conf.Output == outputTensor {
		// The vectors as base64: the raw floats, which become the tensor
		// as they are. A server that ignores it gives lists of numbers,
		// which are read too.
		if _, set := request["encoding_format"]; !set {
			request["encoding_format"] = "base64"
		}
	}
	for _, field := range conf.op.required {
		if value, ok := request[field]; !ok || value == nil {
			return nil, unprocessable("the request has no %q", field)
		}
	}

	return request, nil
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
	name := b.conf.op.messagesField
	list, ok := value.([]any)
	if !ok {
		return nil, unprocessable("%s must be a list of messages, got %s", name, describe(value))
	}
	out := make([]any, len(list))
	for i, element := range list {
		message, ok := element.(map[string]any)
		if !ok {
			return nil, unprocessable("%s[%d] is not a message (a map), but %s", name, i, describe(element))
		}
		copied := make(map[string]any, len(message))
		for key, field := range message {
			copied[key] = field
		}
		if content, ok := message["content"]; ok && content != nil {
			if _, isText := content.(string); !isText {
				b.role, _ = message["role"].(string)
				parts, err := b.contentParts(content, nil)
				if err != nil {
					return nil, unprocessable("%s[%d].content: %v", name, i, err)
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
		return append(parts, b.conf.op.parts.text(v, b.role)), nil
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
		return b.audioPart(payload.WAV(v), payload.ContentTypeWAV, parts)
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
	if err := b.textOnly(); err != nil {
		return nil, err
	}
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
	url := "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)
	return append(parts, b.conf.op.parts.image(url, b.conf.ImageDetail)), nil
}

// audioBytes adds an audio file. In a chat message it must be a WAV or an
// MP3 file, the formats the input_audio part names; the Responses API takes
// any audio file as a data URL.
func (b *requestBuilder) audioBytes(data []byte, parts []any) ([]any, error) {
	kind := payload.SniffMedia(data)
	if b.conf.op.parts.anyAudio && payload.AudioFormat(kind) != "" {
		return b.audioPart(data, kind, parts)
	}
	switch kind {
	case payload.ContentTypeWAV:
		return b.audioPart(data, payload.ContentTypeWAV, parts)
	case payload.ContentTypeMP3:
		return b.audioPart(data, payload.ContentTypeMP3, parts)
	case "":
		return nil, errors.New("bytes that are neither an image (JPEG, PNG) nor audio (WAV, MP3)")
	default:
		return nil, fmt.Errorf("audio of type %s: a message takes WAV or MP3 audio, or an audio buffer", payload.SniffMedia(data))
	}
}

func (b *requestBuilder) audioPart(data []byte, contentType string, parts []any) ([]any, error) {
	if err := b.textOnly(); err != nil {
		return nil, err
	}
	if err := b.countMedia(); err != nil {
		return nil, err
	}
	return append(parts, b.conf.op.parts.audio(data, contentType)), nil
}

// textOnly refuses media in a message that takes only text: an assistant
// turn of the Responses API, whose input_image and input_audio parts are for
// the other roles.
func (b *requestBuilder) textOnly() error {
	if b.conf.op.parts.textOnlyAssistant && b.role == "assistant" {
		return errors.New("an assistant message of the Responses API takes only text")
	}
	return nil
}

// asksForStream reports whether the stream field of a caller's request asks
// for a streamed answer: true, or the text "true".
func asksForStream(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

// partStyle writes the content parts of the messages of an operation.
type partStyle struct {
	// textOnlyAssistant: an assistant message takes text only.
	textOnlyAssistant bool
	// anyAudio: audio of every format the node recognises is sent.
	anyAudio bool
	// text writes text in a message of the role.
	text  func(text, role string) map[string]any
	image func(url, detail string) map[string]any
	audio func(data []byte, contentType string) map[string]any
}

// chatParts are the content parts of chat completion.
var chatParts = partStyle{
	text: func(text, _ string) map[string]any { return map[string]any{"type": "text", "text": text} },
	image: func(url, detail string) map[string]any {
		imageURL := map[string]any{"url": url}
		if detail != "" {
			imageURL["detail"] = detail
		}
		return map[string]any{"type": "image_url", "image_url": imageURL}
	},
	audio: func(data []byte, contentType string) map[string]any {
		return map[string]any{"type": "input_audio",
			"input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(data), "format": payload.AudioFormat(contentType)}}
	},
}

// responsesParts are the content parts of the Responses API: input_text,
// input_image with the URL itself, and input_audio with a data URL in
// audio_url (as its reference describes it, read on 17 December 2026). The
// text of an assistant turn is output_text: the API refuses input_text there.
var responsesParts = partStyle{
	anyAudio:          true,
	textOnlyAssistant: true,
	text: func(text, role string) map[string]any {
		if role == "assistant" {
			return map[string]any{"type": "output_text", "text": text}
		}
		return map[string]any{"type": "input_text", "text": text}
	},
	image: func(url, detail string) map[string]any {
		part := map[string]any{"type": "input_image", "image_url": url}
		if detail != "" {
			part["detail"] = detail
		}
		return part
	},
	audio: func(data []byte, contentType string) map[string]any {
		return map[string]any{"type": "input_audio",
			"audio_url": "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)}
	},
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

// formParts returns the fields of a request as the parts of a multipart
// form, in the order of their names:
//
//   - an audio buffer is a file audio.wav, wrapped in a WAV container;
//   - bytes are a file named by what they are (audio.mp3, image.png, ...),
//     recognised from their first bytes, or else from the content type of
//     the event; servers choose their decoder by the extension;
//   - an image is a file image.jpg or image.png;
//   - a string, a number or a boolean is a text field;
//   - a list is the field repeated, as name[] (timestamp_granularities[]);
//   - a map is a text field holding its JSON.
//
// The field "file" of the operation must be a file.
func (b *requestBuilder) formParts(request map[string]any) ([]util.FormPart, error) {
	if slices.Contains(b.conf.op.required, "file") {
		// A list would be sent as file[], with no field file.
		switch request["file"].(type) {
		case []any, *payload.List:
			return nil, unprocessable("file must be one audio file, not a list")
		}
	}
	names := make([]string, 0, len(request))
	for name := range request {
		names = append(names, name)
	}
	sort.Strings(names)
	var parts []util.FormPart
	for _, name := range names {
		added, err := b.formValue(name, request[name], true)
		if err != nil {
			return nil, unprocessable("%s: %v", name, err)
		}
		parts = append(parts, added...)
	}
	for _, field := range b.conf.op.required {
		if field != "file" {
			continue
		}
		for _, part := range parts {
			if part.Name == "file" && !part.IsFile() {
				return nil, unprocessable("file must be audio: an audio buffer, or the bytes of an audio file")
			}
		}
	}
	return parts, nil
}

func (b *requestBuilder) formValue(name string, value any, listAllowed bool) ([]util.FormPart, error) {
	text := func(t string) ([]util.FormPart, error) { return []util.FormPart{{Name: name, Text: t}}, nil }
	switch v := value.(type) {
	case string:
		return text(v)
	case bool:
		return text(strconv.FormatBool(v))
	case int64:
		return text(strconv.FormatInt(v, 10))
	case uint64:
		return text(strconv.FormatUint(v, 10))
	case float64:
		return text(strconv.FormatFloat(v, 'f', -1, 64))
	case map[string]any:
		ready, err := jsonReady(v)
		if err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(ready)
		if err != nil {
			return nil, err
		}
		return text(string(encoded))
	case []any, *payload.List:
		if !listAllowed {
			return nil, errors.New("a list inside a list has no form in a form")
		}
		items, _ := v.([]any)
		if list, ok := v.(*payload.List); ok {
			for _, item := range list.Items() {
				items = append(items, item)
			}
		}
		repeated := name
		if !strings.HasSuffix(repeated, "[]") {
			repeated += "[]"
		}
		var parts []util.FormPart
		for _, item := range items {
			added, err := b.formValue(repeated, item, false)
			if err != nil {
				return nil, err
			}
			parts = append(parts, added...)
		}
		return parts, nil
	case *payload.Audio:
		return []util.FormPart{{Name: name, File: payload.WAV(v), Filename: "audio.wav", ContentType: payload.ContentTypeWAV}}, nil
	case *payload.Image:
		data, err := v.Bytes()
		if err != nil {
			return nil, fmt.Errorf("the image cannot be encoded: %w", err)
		}
		return b.fileOf(name, data, payload.MediaType(v.ContentType()))
	case *payload.Raw:
		data, _ := v.Bytes()
		contentType := payload.MediaType(v.ContentType())
		if payload.IsImageType(contentType) || payload.AudioFormat(contentType) != "" || payload.SniffMedia(data) != "" {
			return b.fileOf(name, data, contentType)
		}
		decoded, err := expr.DecodeBody(data, v.ContentType())
		if err != nil {
			return nil, err
		}
		return b.formValue(name, decoded, listAllowed)
	case []byte:
		return b.fileOf(name, v, "")
	case nil:
		return nil, errors.New("the value is null")
	}
	return nil, fmt.Errorf("%s has no form in a form", describe(value))
}

// fileOf returns bytes as a file part, named by what they are: recognised
// from their first bytes, or else from contentType, or else from the content
// type of the event.
func (b *requestBuilder) fileOf(name string, data []byte, contentType string) ([]util.FormPart, error) {
	kind := payload.SniffMedia(data)
	if kind == "" {
		kind = payload.MediaType(contentType)
	}
	if kind == "" || kind == payload.ContentTypeOctetStream {
		kind = payload.MediaType(b.ev.GetContentType())
	}
	var filename string
	switch {
	case payload.AudioFormat(kind) != "":
		filename = "audio." + payload.AudioFormat(kind)
	case kind == payload.ContentTypeJPEG:
		filename = "image.jpg"
	case kind == payload.ContentTypePNG:
		filename = "image.png"
	default:
		return nil, errors.New("bytes of a type that is not recognised: give audio (WAV, MP3, FLAC, Ogg, M4A, WebM) or a picture (JPEG, PNG)")
	}
	return []util.FormPart{{Name: name, File: data, Filename: filename, ContentType: kind}}, nil
}
