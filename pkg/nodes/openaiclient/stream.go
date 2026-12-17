// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// errStreamCut is a stream that ended before it said it was over.
var errStreamCut = errors.New("the stream was cut short")

// streamError is an error the service sent inside a stream.
type streamError struct {
	message string
	body    []byte
}

func (e *streamError) Error() string {
	return "the service reported an error in the stream: " + e.message
}

// readEvents reads a stream of server-sent events and calls onData with the
// data of each event, until the event whose data is [DONE]. It returns
// errStreamCut when the stream ends before that event, and the error of the
// reader when reading fails.
//
// Lines starting with ":" are comments; fields other than data (event, id,
// retry) are ignored; the data lines of one event are joined by a line
// break, as the format says.
func readEvents(r io.Reader, onData func(data []byte) error) error {
	reader := bufio.NewReaderSize(r, 64<<10)
	var data bytes.Buffer
	hasData := false
	dispatch := func() (bool, error) {
		if !hasData {
			return false, nil
		}
		payload := data.Bytes()
		hasData = false
		defer data.Reset()
		if string(bytes.TrimSpace(payload)) == "[DONE]" {
			return true, nil
		}
		return false, onData(payload)
	}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			line = bytes.TrimRight(line, "\r\n")
			switch {
			case len(line) == 0:
				done, failure := dispatch()
				if failure != nil {
					return failure
				}
				if done {
					return nil
				}
			case line[0] == ':':
			default:
				field, value, _ := bytes.Cut(line, []byte(":"))
				if string(field) == "data" {
					value = bytes.TrimPrefix(value, []byte(" "))
					if hasData {
						data.WriteByte('\n')
					}
					data.Write(value)
					hasData = true
				}
			}
		}
		if err == io.EOF {
			// An event not followed by a blank line is still an event.
			done, failure := dispatch()
			if failure != nil {
				return failure
			}
			if done {
				return nil
			}
			return errStreamCut
		}
		if err != nil {
			return err
		}
	}
}

// assembler builds, from the chunks of a streamed answer, the document the
// service gives without streaming: a chat completion from chat.completion.chunk
// objects, or a completion from text_completion objects.
type assembler struct {
	chat    bool
	header  map[string]any // id, created, model, system_fingerprint, ...
	choices map[int]*choiceParts
	usage   any
	pieces  int
	// first is called once, with the first chunk that carries some of the
	// answer.
	first func()
}

// choiceParts is what the chunks said of one choice.
type choiceParts struct {
	role          string
	content       strings.Builder
	hasContent    bool
	text          strings.Builder
	extraText     map[string]*strings.Builder // reasoning_content, refusal, ...
	extraOrder    []string
	toolCalls     map[int]map[string]any
	toolArguments map[int]*strings.Builder
	finishReason  any
	stopReason    any
	logprobs      []any
}

func newAssembler(chat bool, first func()) *assembler {
	return &assembler{chat: chat, header: map[string]any{}, choices: map[int]*choiceParts{}, first: first}
}

// add takes one chunk.
func (a *assembler) add(data []byte) error {
	var chunk map[string]any
	if err := json.Unmarshal(data, &chunk); err != nil || chunk == nil {
		return fmt.Errorf("a piece of the stream is not a JSON object: %s", abbreviate(string(data)))
	}
	if failure, ok := chunk["error"]; ok && failure != nil {
		message := fmt.Sprint(failure)
		if m, ok := failure.(map[string]any); ok {
			if text, ok := m["message"].(string); ok {
				message = text
			}
		}
		body, _ := json.Marshal(map[string]any{"error": failure})
		return &streamError{message: message, body: body}
	}
	a.pieces++
	for key, value := range chunk {
		switch key {
		case "choices", "object":
		case "usage":
			// Some servers repeat a usage of zeros in every chunk: the last
			// one counts, and it is the one with the totals.
			if value != nil {
				a.usage = value
			}
		default:
			if value != nil {
				if _, seen := a.header[key]; !seen || key == "model" || key == "system_fingerprint" {
					a.header[key] = value
				}
			}
		}
	}
	choices, _ := chunk["choices"].([]any)
	carries := false
	for _, element := range choices {
		choice, ok := element.(map[string]any)
		if !ok {
			continue
		}
		index := 0
		if i, ok := choice["index"].(float64); ok {
			index = int(i)
		}
		parts := a.choices[index]
		if parts == nil {
			parts = &choiceParts{extraText: map[string]*strings.Builder{}, toolCalls: map[int]map[string]any{}, toolArguments: map[int]*strings.Builder{}}
			a.choices[index] = parts
		}
		if reason, ok := choice["finish_reason"]; ok && reason != nil {
			parts.finishReason = reason
		}
		if reason, ok := choice["stop_reason"]; ok && reason != nil {
			parts.stopReason = reason
		}
		if logprobs, ok := choice["logprobs"].(map[string]any); ok {
			if content, ok := logprobs["content"].([]any); ok {
				parts.logprobs = append(parts.logprobs, content...)
			}
		}
		if text, ok := choice["text"].(string); ok {
			parts.text.WriteString(text)
			carries = carries || text != ""
		}
		delta, _ := choice["delta"].(map[string]any)
		if a.addDelta(parts, delta) {
			carries = true
		}
	}
	if carries && a.first != nil {
		a.first()
		a.first = nil
	}
	return nil
}

// addDelta adds the delta of a chat chunk to a choice, and reports whether
// it carried some of the answer.
func (a *assembler) addDelta(parts *choiceParts, delta map[string]any) bool {
	carries := false
	for key, value := range delta {
		switch key {
		case "role":
			if role, ok := value.(string); ok && role != "" {
				parts.role = role
			}
		case "content":
			if text, ok := value.(string); ok {
				parts.content.WriteString(text)
				parts.hasContent = true
				carries = carries || text != ""
			}
		case "tool_calls":
			calls, _ := value.([]any)
			for position, element := range calls {
				call, ok := element.(map[string]any)
				if !ok {
					continue
				}
				index := position
				if i, ok := call["index"].(float64); ok {
					index = int(i)
				}
				a.addToolCall(parts, index, call)
				carries = true
			}
		default:
			// Text a server streams next to the content (reasoning_content of
			// vLLM, refusal of OpenAI) is joined the same way.
			if text, ok := value.(string); ok {
				builder := parts.extraText[key]
				if builder == nil {
					builder = &strings.Builder{}
					parts.extraText[key] = builder
					parts.extraOrder = append(parts.extraOrder, key)
				}
				builder.WriteString(text)
				carries = carries || text != ""
			}
		}
	}
	return carries
}

// addToolCall merges a piece of a tool call: the id, type and name come once,
// the arguments in pieces.
func (a *assembler) addToolCall(parts *choiceParts, index int, piece map[string]any) {
	call := parts.toolCalls[index]
	if call == nil {
		call = map[string]any{}
		parts.toolCalls[index] = call
		parts.toolArguments[index] = &strings.Builder{}
	}
	for key, value := range piece {
		switch key {
		case "index":
		case "function":
			function, _ := value.(map[string]any)
			target, _ := call["function"].(map[string]any)
			if target == nil {
				target = map[string]any{}
				call["function"] = target
			}
			for name, field := range function {
				if name == "arguments" {
					if text, ok := field.(string); ok {
						parts.toolArguments[index].WriteString(text)
					}
					continue
				}
				if field != nil && field != "" {
					target[name] = field
				}
			}
		default:
			if value != nil && value != "" {
				call[key] = value
			}
		}
	}
}

// document returns the assembled document, as JSON.
func (a *assembler) document() ([]byte, error) {
	doc := map[string]any{}
	for key, value := range a.header {
		doc[key] = value
	}
	if a.chat {
		doc["object"] = "chat.completion"
	} else {
		doc["object"] = "text_completion"
	}
	indexes := make([]int, 0, len(a.choices))
	for index := range a.choices {
		indexes = append(indexes, index)
	}
	sort.Ints(indexes)
	choices := make([]any, 0, len(indexes))
	for _, index := range indexes {
		parts := a.choices[index]
		choice := map[string]any{"index": index, "finish_reason": parts.finishReason}
		if parts.stopReason != nil {
			choice["stop_reason"] = parts.stopReason
		}
		if parts.logprobs != nil {
			choice["logprobs"] = map[string]any{"content": parts.logprobs}
		}
		if !a.chat {
			choice["text"] = parts.text.String()
			choices = append(choices, choice)
			continue
		}
		role := parts.role
		if role == "" {
			role = "assistant"
		}
		message := map[string]any{"role": role, "content": nil}
		if parts.hasContent {
			message["content"] = parts.content.String()
		}
		for _, key := range parts.extraOrder {
			message[key] = parts.extraText[key].String()
		}
		if len(parts.toolCalls) > 0 {
			order := make([]int, 0, len(parts.toolCalls))
			for i := range parts.toolCalls {
				order = append(order, i)
			}
			sort.Ints(order)
			calls := make([]any, 0, len(order))
			for _, i := range order {
				call := parts.toolCalls[i]
				function, _ := call["function"].(map[string]any)
				if function == nil {
					function = map[string]any{}
					call["function"] = function
				}
				function["arguments"] = parts.toolArguments[i].String()
				calls = append(calls, call)
			}
			message["tool_calls"] = calls
		}
		choice["message"] = message
		choices = append(choices, choice)
	}
	doc["choices"] = choices
	if a.usage != nil {
		doc["usage"] = a.usage
	}
	return json.Marshal(doc)
}
