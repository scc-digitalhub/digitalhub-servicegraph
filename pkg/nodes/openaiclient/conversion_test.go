// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Values of every kind the conversion tables of the design have a row for.
type samples struct {
	jpeg, png, wav, mp3, flac []byte
	audio                     *payload.Audio
	frame                     *payload.Image
}

func newSamples(t *testing.T) samples {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	require.NoError(t, png.Encode(&buf, img))
	audio := payload.NewPCM(make([]byte, 8), 8000, 16, 1, "lpcm")
	frame, err := payload.NewI420Image(make([]byte, 4*4*3/2), 4, 4, 80)
	require.NoError(t, err)
	return samples{
		jpeg:  sampleJPEG(t, 4, 4),
		png:   buf.Bytes(),
		wav:   payload.WAV(audio),
		mp3:   []byte("ID3\x04\x00\x00\x00\x00\x00\x00"),
		flac:  []byte("fLaC\x00\x00\x00\x22"),
		audio: audio,
		frame: frame,
	}
}

func dataURL(contentType string, data []byte) string {
	return "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// builderFor returns the request builder of a node with the spec, for an
// event with the given content type.
func builderFor(t *testing.T, spec, contentType string) *requestBuilder {
	t.Helper()
	conf, err := parseConfiguration(specOf(t, spec))
	require.NoError(t, err)
	ev, err := streams.NewGenericEvent(context.Background(), nil, "", "", map[string]string{"Content-Type": contentType}, nil, 200)
	require.NoError(t, err)
	return &requestBuilder{conf: conf, ctx: context.Background(), ev: ev, role: "user"}
}

// asJSON is a value as the server receives it in a JSON request.
func asJSON(t *testing.T, value any) any {
	t.Helper()
	ready, err := jsonReady(value)
	require.NoError(t, err)
	data, err := json.Marshal(ready)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

// Design, section 4, the first table: every row, for chat and for the
// Responses API, as the JSON the server receives.
func TestMessageContentTable(t *testing.T) {
	s := newSamples(t)
	frameJPEG, err := s.frame.Bytes()
	require.NoError(t, err)
	imageChat := func(url string) any {
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url, "detail": "high"}}
	}
	audioChat := func(data []byte, format string) any {
		return map[string]any{"type": "input_audio", "input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(data), "format": format}}
	}
	handMade := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.org/a.png"}}

	rows := []struct {
		name      string
		value     any
		chat      []any // nil: an error
		responses []any
		problem   string
	}{
		{name: "a string", value: "hello",
			chat:      []any{map[string]any{"type": "text", "text": "hello"}},
			responses: []any{map[string]any{"type": "input_text", "text": "hello"}}},
		{name: "an image part", value: payload.NewEncodedImage(s.jpeg, "image/jpeg"),
			chat:      []any{imageChat(dataURL("image/jpeg", s.jpeg))},
			responses: []any{map[string]any{"type": "input_image", "image_url": dataURL("image/jpeg", s.jpeg), "detail": "high"}}},
		{name: "a decoded frame, encoded once as a JPEG", value: s.frame,
			chat: []any{imageChat(dataURL("image/jpeg", frameJPEG))}},
		{name: "bytes that are a JPEG", value: s.jpeg, chat: []any{imageChat(dataURL("image/jpeg", s.jpeg))}},
		{name: "bytes that are a PNG", value: s.png, chat: []any{imageChat(dataURL("image/png", s.png))}},
		{name: "a raw part of an image type", value: payload.NewRaw(s.png, "image/png"), chat: []any{imageChat(dataURL("image/png", s.png))}},
		{name: "an audio buffer, as WAV", value: s.audio,
			chat:      []any{audioChat(s.wav, "wav")},
			responses: []any{map[string]any{"type": "input_audio", "audio_url": dataURL("audio/wav", s.wav)}}},
		{name: "bytes that are a WAV file", value: s.wav, chat: []any{audioChat(s.wav, "wav")}},
		{name: "bytes that are an MP3 file", value: s.mp3, chat: []any{audioChat(s.mp3, "mp3")}},
		{name: "a raw part of a WAV file (the media node's wav)", value: payload.NewRaw(s.wav, "audio/wav"), chat: []any{audioChat(s.wav, "wav")}},
		{name: "a raw part of JSON text", value: payload.NewRaw([]byte(`"caption"`), "application/json"),
			chat: []any{map[string]any{"type": "text", "text": "caption"}}},
		{name: "a list: its elements, in order", value: []any{"look:", s.png},
			chat: []any{map[string]any{"type": "text", "text": "look:"}, imageChat(dataURL("image/png", s.png))}},
		{name: "a list part (the crops of a picture)",
			value: payload.NewList([]streams.Part{payload.NewEncodedImage(s.jpeg, "image/jpeg"), payload.NewRaw(s.png, "image/png")}),
			chat:  []any{imageChat(dataURL("image/jpeg", s.jpeg)), imageChat(dataURL("image/png", s.png))}},
		{name: "a map, as it is", value: handMade, chat: []any{handMade}, responses: []any{handMade}},
		{name: "FLAC bytes in a chat message", value: s.flac, problem: "a message takes WAV or MP3 audio",
			responses: []any{map[string]any{"type": "input_audio", "audio_url": dataURL("audio/flac", s.flac)}}},
		{name: "a number", value: float64(42), problem: "a number has no form in a message"},
		{name: "a boolean", value: true, problem: "a boolean has no form in a message"},
		{name: "a tensor", value: mustTensor(t), problem: "a tensor has no form in a message"},
		{name: "null", value: nil, problem: "null"},
		{name: "bytes of no known type", value: []byte{1, 2, 3}, problem: "neither an image (JPEG, PNG) nor audio (WAV, MP3)"},
		{name: "a raw part of nothing", value: payload.NewRaw(nil, "text/plain"), problem: "empty (null)"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			chat := builderFor(t, "base_url: http://x\nmodel: m\nimage_detail: high\nmessages: [{role: user, content: hi}]\n", "")
			parts, err := chat.contentParts(row.value, nil)
			if row.chat == nil {
				require.Error(t, err)
				assert.Contains(t, err.Error(), row.problem)
			} else {
				require.NoError(t, err)
				assert.Equal(t, row.chat, asJSON(t, parts))
			}
			if row.responses != nil {
				responses := builderFor(t, "base_url: http://x\noperation: responses\nmodel: m\nimage_detail: high\nparams: {input: x}\n", "")
				parts, err := responses.contentParts(row.value, nil)
				require.NoError(t, err)
				assert.Equal(t, row.responses, asJSON(t, parts))
			}
		})
	}
}

func mustTensor(t *testing.T) *payload.Tensor {
	t.Helper()
	tensor, err := payload.NewTensor("x", "FP32", []int64{1}, make([]byte, 4))
	require.NoError(t, err)
	return tensor
}

// formField is a part of a multipart form as the server reads it.
type formField struct {
	Name, Filename, ContentType, Value string
}

// received encodes parts as the node does and reads them back as a server.
func received(t *testing.T, parts []util.FormPart) []formField {
	t.Helper()
	body, contentType, err := util.EncodeMultipartForm(parts)
	require.NoError(t, err)
	_, params, err := mime.ParseMediaType(contentType)
	require.NoError(t, err)
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var out []formField
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			return out
		}
		require.NoError(t, err)
		data, _ := io.ReadAll(part)
		out = append(out, formField{part.FormName(), part.FileName(), part.Header.Get("Content-Type"), string(data)})
	}
}

// Design, section 4, the second table: every row, as the multipart parts the
// server receives.
func TestFormFieldTable(t *testing.T) {
	s := newSamples(t)
	frameJPEG, err := s.frame.Bytes()
	require.NoError(t, err)
	file := func(name, filename, contentType string, data []byte) []formField {
		return []formField{{name, filename, contentType, string(data)}}
	}
	text := func(name, value string) []formField { return []formField{{Name: name, Value: value}} }

	rows := []struct {
		name         string
		value        any
		eventType    string // the content type of the event
		want         []formField
		problem      string
		fieldName    string
		skipReceived bool
	}{
		{name: "an audio buffer", value: s.audio, want: file("file", "audio.wav", "audio/wav", s.wav)},
		{name: "WAV bytes", value: s.wav, want: file("file", "audio.wav", "audio/wav", s.wav)},
		{name: "MP3 bytes", value: s.mp3, want: file("file", "audio.mp3", "audio/mpeg", s.mp3)},
		{name: "FLAC bytes", value: s.flac, want: file("file", "audio.flac", "audio/flac", s.flac)},
		{name: "Ogg bytes", value: []byte("OggS\x00"), want: file("file", "audio.ogg", "audio/ogg", []byte("OggS\x00"))},
		{name: "M4A bytes", value: []byte("\x00\x00\x00\x20ftypM4A "), want: file("file", "audio.m4a", "audio/mp4", []byte("\x00\x00\x00\x20ftypM4A "))},
		{name: "WebM bytes", value: []byte{0x1A, 0x45, 0xDF, 0xA3}, want: file("file", "audio.webm", "audio/webm", []byte{0x1A, 0x45, 0xDF, 0xA3})},
		{name: "bytes of no known type, named by the event", value: []byte{1, 2, 3}, eventType: "audio/x-m4a",
			want: file("file", "audio.m4a", "audio/x-m4a", []byte{1, 2, 3})},
		{name: "bytes of no known type", value: []byte{1, 2, 3}, problem: "not recognised"},
		{name: "an image part", value: payload.NewEncodedImage(s.png, "image/png"), want: file("file", "image.png", "image/png", s.png)},
		{name: "a decoded frame", value: s.frame, want: file("file", "image.jpg", "image/jpeg", frameJPEG)},
		{name: "JPEG bytes", value: s.jpeg, want: file("file", "image.jpg", "image/jpeg", s.jpeg)},
		{name: "a raw part of a WAV file", value: payload.NewRaw(s.wav, "audio/wav"), want: file("file", "audio.wav", "audio/wav", s.wav)},
		{name: "a raw part of JSON", value: payload.NewRaw([]byte(`{"a": 1}`), "application/json"), fieldName: "options",
			want: text("options", `{"a":1}`)},
		{name: "a string", value: "de", fieldName: "language", want: text("language", "de")},
		{name: "a boolean", value: true, fieldName: "flag", want: text("flag", "true")},
		{name: "an integer", value: int64(-3), fieldName: "n", want: text("n", "-3")},
		{name: "an unsigned integer", value: uint64(7), fieldName: "n", want: text("n", "7")},
		{name: "a whole JSON number", value: float64(0), fieldName: "temperature", want: text("temperature", "0")},
		{name: "a fraction", value: 0.25, fieldName: "temperature", want: text("temperature", "0.25")},
		{name: "a map, as JSON text", value: map[string]any{"type": "auto", "size": float64(2)}, fieldName: "chunking_strategy",
			want: text("chunking_strategy", `{"size":2,"type":"auto"}`)},
		{name: "a list, repeated as name[]", value: []any{"word", "segment"}, fieldName: "timestamp_granularities",
			want: []formField{{Name: "timestamp_granularities[]", Value: "word"}, {Name: "timestamp_granularities[]", Value: "segment"}}},
		{name: "a list whose name ends in []", value: []any{"word"}, fieldName: "include[]", want: text("include[]", "word")},
		{name: "a list part", value: payload.NewList([]streams.Part{payload.NewRaw([]byte("a"), "text/plain")}), fieldName: "tags",
			want: text("tags[]", "a")},
		{name: "a list in a list", value: []any{[]any{"x"}}, fieldName: "nested", problem: "a list inside a list"},
		{name: "null", value: nil, fieldName: "prompt", problem: "null"},
		{name: "a tensor", value: mustTensor(t), fieldName: "x", problem: "a tensor has no form in a form"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			b := builderFor(t, "base_url: http://x\noperation: transcription\nmodel: m\nparam_exprs: {file: body}\n", row.eventType)
			name := row.fieldName
			if name == "" {
				name = "file"
			}
			parts, err := b.formValue(name, row.value, true)
			if row.problem != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), row.problem)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, row.want, received(t, parts))
		})
	}
}

// The field file must be one file: text or a list is refused before the
// service is called.
func TestFormFileMustBeAFile(t *testing.T) {
	b := builderFor(t, "base_url: http://x\noperation: transcription\nmodel: m\nparam_exprs: {file: body}\n", "")
	for problem, file := range map[string]any{
		"file must be audio":          "a text",
		"file must be one audio file": []any{newSamples(t).wav},
	} {
		_, err := b.formParts(map[string]any{"model": "m", "file": file})
		require.Error(t, err)
		assert.Contains(t, err.Error(), problem)
		assert.Equal(t, 422, statusOf(err))
	}
}
