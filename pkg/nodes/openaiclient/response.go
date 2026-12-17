// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
)

// Headers the node adds to its result, from the response document.
const (
	HeaderModel        = "X-OpenAI-Model"
	HeaderFinishReason = "X-OpenAI-Finish-Reason"
	HeaderInputTokens  = "X-OpenAI-Input-Tokens"
	HeaderOutputTokens = "X-OpenAI-Output-Tokens"
)

const contentTypeText = "text/plain; charset=utf-8"

// badAnswer is the failure of a response the node cannot read as the answer
// it asked for: 502, the service did not give what was asked.
func badAnswer(format string, args ...any) error {
	return &statusError{status: http.StatusBadGateway, err: fmt.Errorf(format, args...)}
}

// answer is what the node read from a successful response.
type answer struct {
	// doc is the response document; nil when the answer is not JSON (a
	// transcription asked as text, audio).
	doc map[string]any
	// text is the text of the answer, when hasText.
	text    string
	hasText bool
	// usage, from the document; -1 when it does not say.
	inputTokens, outputTokens int64
	model, finishReason       string
}

// read reads a successful response of the operation.
func (op operation) read(body []byte, contentType string) (*answer, error) {
	mediaType := payload.MediaType(contentType)
	isJSON := mediaType == payload.ContentTypeJSON || strings.HasSuffix(mediaType, "+json")
	switch op.reply {
	case replyTranscript:
		if !isJSON {
			// The text itself (response_format text, srt, vtt).
			return &answer{text: string(body), hasText: true, inputTokens: -1, outputTokens: -1}, nil
		}
	case replyAudio:
		if isJSON || strings.HasPrefix(mediaType, "text/") {
			return nil, badAnswer("the service answered with %s, not audio", mediaType)
		}
		return &answer{inputTokens: -1, outputTokens: -1}, nil
	}
	a, err := readJSONAnswer(body, contentType)
	if err != nil {
		return nil, err
	}
	if op.text != nil {
		a.text, a.hasText = op.text(a.doc)
	}
	return a, nil
}

// readJSONAnswer decodes a successful response that is a JSON document.
func readJSONAnswer(body []byte, contentType string) (*answer, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil || doc == nil {
		described := payload.MediaType(contentType)
		if described == "" {
			described = "no content type"
		}
		return nil, badAnswer("the service did not answer with a JSON object (%s, %d bytes)", described, len(body))
	}
	a := &answer{doc: doc, inputTokens: -1, outputTokens: -1}
	a.model, _ = doc["model"].(string)
	if choice := firstChoice(doc); choice != nil {
		a.finishReason, _ = choice["finish_reason"].(string)
	} else if status, ok := doc["status"].(string); ok {
		// The Responses API: why an incomplete answer stopped, or the
		// status of a complete one.
		a.finishReason = status
		if details, ok := doc["incomplete_details"].(map[string]any); ok {
			if reason, ok := details["reason"].(string); ok && reason != "" {
				a.finishReason = reason
			}
		}
	}
	if usage, ok := doc["usage"].(map[string]any); ok {
		a.inputTokens = number(usage, "prompt_tokens", "input_tokens")
		a.outputTokens = number(usage, "completion_tokens", "output_tokens")
	}
	return a, nil
}

// number returns the first of the named fields that is a number, as an
// integer; -1 when there is none.
func number(m map[string]any, names ...string) int64 {
	for _, name := range names {
		if value, ok := m[name].(float64); ok {
			return int64(value)
		}
	}
	return -1
}

// headers adds the X-OpenAI-* headers of the answer to headers.
func (a *answer) headers(headers map[string]string) {
	if a.model != "" {
		util.SetHeader(headers, HeaderModel, a.model)
	}
	if a.finishReason != "" {
		util.SetHeader(headers, HeaderFinishReason, a.finishReason)
	}
	if a.inputTokens >= 0 {
		util.SetHeader(headers, HeaderInputTokens, strconv.FormatInt(a.inputTokens, 10))
	}
	if a.outputTokens >= 0 {
		util.SetHeader(headers, HeaderOutputTokens, strconv.FormatInt(a.outputTokens, 10))
	}
}

func firstChoice(doc map[string]any) map[string]any {
	choices, _ := doc["choices"].([]any)
	if len(choices) == 0 {
		return nil
	}
	choice, _ := choices[0].(map[string]any)
	return choice
}

// chatText is the text of a chat completion: the content of the message of
// the first choice. Some servers give the content as a list of parts; their
// texts are joined.
func chatText(doc map[string]any) (string, bool) {
	choice := firstChoice(doc)
	if choice == nil {
		return "", false
	}
	message, _ := choice["message"].(map[string]any)
	switch content := message["content"].(type) {
	case string:
		return content, true
	case []any:
		var texts []string
		for _, element := range content {
			if part, ok := element.(map[string]any); ok {
				if text, ok := part["text"].(string); ok {
					texts = append(texts, text)
				}
			}
		}
		return strings.Join(texts, ""), len(texts) > 0
	}
	return "", false
}

// transcriptText is the text of a transcription or translation in JSON
// (response_format json or verbose_json).
func transcriptText(doc map[string]any) (string, bool) {
	text, ok := doc["text"].(string)
	return text, ok
}

// responsesText is the text of an answer of the Responses API: the texts of
// the output_text parts of its message items, joined.
func responsesText(doc map[string]any) (string, bool) {
	output, _ := doc["output"].([]any)
	var texts []string
	for _, element := range output {
		item, _ := element.(map[string]any)
		if item["type"] != "message" {
			continue
		}
		parts, _ := item["content"].([]any)
		for _, p := range parts {
			part, _ := p.(map[string]any)
			if part["type"] == "output_text" {
				if text, ok := part["text"].(string); ok {
					texts = append(texts, text)
				}
			}
		}
	}
	return strings.Join(texts, ""), len(texts) > 0
}

// embeddingsTensor returns the vectors of an embeddings answer as one FP32
// tensor of shape [inputs, dimensions], in the order of the inputs. A vector
// is base64 (the little-endian floats, as encoding_format base64 gives them)
// or a list of numbers.
func embeddingsTensor(doc map[string]any, name string) (*payload.Tensor, error) {
	data, _ := doc["data"].([]any)
	if len(data) == 0 {
		return nil, badAnswer("the answer has no embeddings")
	}
	vectors := make([][]byte, len(data))
	dimensions := -1
	for position, element := range data {
		item, _ := element.(map[string]any)
		index := position
		if i, ok := item["index"].(float64); ok {
			index = int(i)
		}
		if index < 0 || index >= len(data) || vectors[index] != nil {
			return nil, badAnswer("the embeddings have an index out of order: %d", index)
		}
		var raw []byte
		switch v := item["embedding"].(type) {
		case string:
			decoded, err := base64.StdEncoding.DecodeString(v)
			if err != nil || len(decoded)%4 != 0 {
				return nil, badAnswer("embedding %d is not base64 of 32-bit floats", index)
			}
			raw = decoded
		case []any:
			raw = make([]byte, 0, 4*len(v))
			for _, number := range v {
				f, ok := number.(float64)
				if !ok {
					return nil, badAnswer("embedding %d holds something that is not a number", index)
				}
				raw = binary.LittleEndian.AppendUint32(raw, math.Float32bits(float32(f)))
			}
		default:
			return nil, badAnswer("embedding %d is missing", index)
		}
		if dimensions >= 0 && len(raw)/4 != dimensions {
			return nil, badAnswer("the embeddings have different sizes (%d and %d)", dimensions, len(raw)/4)
		}
		dimensions = len(raw) / 4
		vectors[index] = raw
	}
	values := make([]byte, 0, len(vectors)*dimensions*4)
	for _, v := range vectors {
		values = append(values, v...)
	}
	tensor, err := payload.NewTensor(name, "FP32", []int64{int64(len(vectors)), int64(dimensions)}, values)
	if err != nil {
		return nil, badAnswer("%v", err)
	}
	return tensor, nil
}

// completionText is the text of a completion: that of the first choice.
func completionText(doc map[string]any) (string, bool) {
	choice := firstChoice(doc)
	if choice == nil {
		return "", false
	}
	text, ok := choice["text"].(string)
	return text, ok
}

// jsonOfAnswer returns the JSON a model answered with: the whole answer when
// it is JSON; otherwise the content of the first Markdown code fence that
// holds valid JSON, which models add around JSON, often with text before or
// after it ("```json\n{...}\n```\n\n**Explanation:** ..."). ok is false when
// there is none.
func jsonOfAnswer(text string) (string, bool) {
	trimmed := strings.TrimSpace(text)
	if json.Valid([]byte(trimmed)) {
		return trimmed, true
	}
	rest := trimmed
	for {
		start := strings.Index(rest, "```")
		if start < 0 {
			return "", false
		}
		rest = rest[start+3:]
		end := strings.Index(rest, "```")
		if end < 0 {
			return "", false
		}
		inner := rest[:end]
		rest = rest[end+3:]
		if newline := strings.IndexByte(inner, '\n'); newline >= 0 && !strings.ContainsAny(inner[:newline], "{[\"") {
			// The rest of the first line names the language.
			inner = inner[newline+1:]
		}
		inner = strings.TrimSpace(inner)
		if json.Valid([]byte(inner)) {
			return inner, true
		}
	}
}

// result is the content of the resulting event: a part, or a body with its
// content type.
type result struct {
	part        streams.Part
	body        []byte
	contentType string
}

// output reads the result the node gives from a successful response, by
// the output setting, and applies output_expr.
func (n *node) output(msg streams.Event, body []byte, headers map[string]string, status int, a *answer) (result, error) {
	conf := n.conf
	var out result
	var text string
	switch conf.Output {
	case outputResponse:
		out = result{body: body, contentType: util.GetHeader(headers, "Content-Type")}
		if out.contentType == "" {
			switch {
			case conf.op.reply == replyAudio && payload.SniffMedia(body) != "":
				out.contentType = payload.SniffMedia(body)
			case conf.op.reply == replyAudio:
				out.contentType = payload.ContentTypeOctetStream
			default:
				out.contentType = payload.ContentTypeJSON
			}
		}
	case outputTensor:
		tensor, err := embeddingsTensor(a.doc, conf.TensorName)
		if err != nil {
			return result{}, err
		}
		out = result{part: tensor, contentType: tensor.ContentType()}
	case outputText, outputJSON:
		text = a.text
		if !a.hasText {
			return result{}, badAnswer("the answer has no text (finish_reason: %s)", orUnknown(a.finishReason))
		}
		if conf.Output == outputText {
			out = result{body: []byte(text), contentType: contentTypeText}
			break
		}
		document, ok := jsonOfAnswer(text)
		if !ok {
			return result{}, badAnswer("the answer is not JSON (finish_reason: %s): %s", orUnknown(a.finishReason), abbreviate(text))
		}
		text = document
		out = result{body: []byte(document), contentType: payload.ContentTypeJSON}
	}
	if conf.outputExpr == nil {
		return out, nil
	}

	// The expression sees the result as an event of this flow: the result
	// as its body, the headers and status of the response with the
	// X-OpenAI-* headers, the parts and origin of msg.
	eventHeaders := make(map[string]string, len(headers)+1)
	for name, value := range headers {
		eventHeaders[name] = value
	}
	util.SetHeader(eventHeaders, "Content-Type", out.contentType)
	a.headers(eventHeaders)
	builder := streams.Derive(msg).WithBody(out.body)
	if out.part != nil {
		builder.WithMainPart(out.part)
	}
	response, err := builder.WithHeaders(eventHeaders).WithStatus(status).Build()
	if err != nil {
		return result{}, err
	}
	vars := expr.EventVars(response)
	if conf.Output == outputText {
		// The text is text, also when it looks like JSON.
		vars[expr.VarBody] = text
	}
	evaluated, err := conf.outputExpr.EvalResult(response.GetContext(), vars)
	if err != nil {
		return result{}, exprFailure("output_expr", err)
	}
	if evaluated.Part != nil {
		return result{part: evaluated.Part, contentType: evaluated.Part.ContentType()}, nil
	}
	return result{body: evaluated.Body, contentType: evaluated.ContentType}, nil
}

func orUnknown(text string) string {
	if text == "" {
		return "not given"
	}
	return text
}

// abbreviate shortens a text for an error message, to at most 200 bytes and
// at the boundary of a character.
func abbreviate(text string) string {
	const limit = 200
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= limit {
		return text
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}
