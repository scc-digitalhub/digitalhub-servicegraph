// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// audioEvent returns an event carrying 16-bit mono PCM at 16 kHz.
func audioEvent(t testing.TB, samples int) (streams.Event, *payload.Audio) {
	t.Helper()
	audio := payload.NewPCM(make([]byte, 2*samples), 16000, 16, 1, "lpcm")
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(audio).Build()
	require.NoError(t, err)
	return ev, audio
}

func TestDataURL(t *testing.T) {
	jpg := jpegBytes(t, 8, 6)
	imageEvent, err := streams.NewGenericEvent(context.Background(), jpg, "", "",
		map[string]string{"Content-Type": "image/jpeg"}, nil, 200)
	require.NoError(t, err)

	url := evalOver(t, imageEvent, "data_url(body)").(string)
	assert.Equal(t, "data:image/jpeg;base64,"+base64.StdEncoding.EncodeToString(jpg), url)

	// Bytes are recognised from their header.
	assert.Equal(t, url, evalOver(t, imageEvent, "data_url(bytes(body))"))

	// A decoded frame is encoded once, as a JPEG.
	frame, _ := frameEvent(t, 16, 8)
	assert.True(t, strings.HasPrefix(evalOver(t, frame, "data_url(body)").(string), "data:image/jpeg;base64,/9j/"))

	// Audio is a WAV file.
	audio, part := audioEvent(t, 160)
	wavURL := evalOver(t, audio, "data_url(body)").(string)
	require.True(t, strings.HasPrefix(wavURL, "data:audio/wav;base64,"))
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(wavURL, "data:audio/wav;base64,"))
	require.NoError(t, err)
	assert.Equal(t, payload.WAV(part), data)

	// The content type can be given.
	assert.Equal(t, "data:image/webp;base64,AQID", evalOver(t, imageEvent, `data_url(b"\x01\x02\x03", "image/webp")`))
}

func TestDataURLErrors(t *testing.T) {
	ev := jsonEvent(t, `{"text": "hello"}`)
	assert.Contains(t, evalError(t, ev, `data_url(b"\x01\x02\x03")`), "not recognised")
	assert.Contains(t, evalError(t, ev, `data_url(body.text)`), "must be an image, an audio buffer or bytes")
	assert.Contains(t, evalError(t, ev, `data_url(b"\x01", "")`), "content type")
}

func TestWAV(t *testing.T) {
	audio, part := audioEvent(t, 100)
	data := evalOver(t, audio, "wav(body)").([]byte)
	assert.Equal(t, payload.WAV(part), data)
	assert.Equal(t, payload.ContentTypeWAV, payload.SniffMedia(data))
	assert.Len(t, data, 44+200)

	// Inside a JSON result the file is base64, as any bytes.
	program, err := Compile(`{"audio": wav(body)}`)
	require.NoError(t, err)
	body, _, err := program.EvalBody(context.Background(), EventVars(audio))
	require.NoError(t, err)
	assert.Contains(t, string(body), base64.StdEncoding.EncodeToString(data[:12]))

	assert.Contains(t, evalError(t, jsonEvent(t, `{}`), "wav(body)"), "must be an audio buffer")
}

func TestCosine(t *testing.T) {
	ev := jsonEvent(t, `{"a": [1, 0, 1], "b": [1, 0, 1], "c": [0, 1, 0], "d": [-1, 0, -1]}`)
	assert.InDelta(t, 1.0, evalOver(t, ev, "cosine(body.a, body.b)"), 1e-12)
	assert.InDelta(t, 0.0, evalOver(t, ev, "cosine(body.a, body.c)"), 1e-12)
	assert.InDelta(t, -1.0, evalOver(t, ev, "cosine(body.a, body.d)"), 1e-12)
	assert.InDelta(t, 1.0, evalOver(t, ev, "cosine([1, 2], [2.0, 4.0])"), 1e-12)

	assert.Contains(t, evalError(t, ev, "cosine(body.a, [1.0])"), "different lengths")
	assert.Contains(t, evalError(t, ev, "cosine([0, 0], [1, 1])"), "all zeros")
	assert.Contains(t, evalError(t, ev, "cosine([], [])"), "empty")
	assert.Contains(t, evalError(t, ev, `cosine(["x"], [1])`), "not a number")
}

// The cost of data_url follows the size of the URL, so the cost limit bounds
// how many large pictures an expression can encode.
func TestDataURLCost(t *testing.T) {
	SetCostLimit(1000)
	defer SetCostLimit(0)
	ev, err := streams.NewGenericEvent(context.Background(), jpegBytes(t, 400, 400), "", "",
		map[string]string{"Content-Type": "image/jpeg"}, nil, 200)
	require.NoError(t, err)
	program, err := Compile("lists.range(50).map(i, size(data_url(body)))")
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cost limit")
}

// EvalValue leaves typed parts where they are in the result.
func TestEvalValueKeepsParts(t *testing.T) {
	ev, frame := frameEvent(t, 16, 8)
	program, err := Compile(`{"picture": body, "all": [body, "text"], "n": 1}`)
	require.NoError(t, err)
	value, err := program.EvalValue(context.Background(), EventVars(ev))
	require.NoError(t, err)
	result := value.(map[string]any)
	assert.Same(t, frame, result["picture"])
	assert.Equal(t, []any{frame, "text"}, result["all"])
	assert.Equal(t, int64(1), result["n"])

	// A part as the whole result is that part.
	program, err = Compile("body")
	require.NoError(t, err)
	value, err = program.EvalValue(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Same(t, frame, value)
}

func TestSniffMedia(t *testing.T) {
	audio := payload.NewPCM(make([]byte, 4), 8000, 16, 1, "lpcm")
	for name, c := range map[string]struct {
		data []byte
		want string
	}{
		"jpeg":      {jpegBytes(t, 2, 2), "image/jpeg"},
		"png":       {[]byte("\x89PNG\r\n\x1a\n...."), "image/png"},
		"wav":       {payload.WAV(audio), "audio/wav"},
		"mp3 id3":   {[]byte("ID3\x04\x00"), "audio/mpeg"},
		"mp3 frame": {[]byte{0xFF, 0xFB, 0x90, 0x00}, "audio/mpeg"},
		"aac adts":  {[]byte{0xFF, 0xF1, 0x50, 0x80}, ""},
		"flac":      {[]byte("fLaC\x00"), "audio/flac"},
		"ogg":       {[]byte("OggS\x00"), "audio/ogg"},
		"m4a":       {[]byte("\x00\x00\x00\x20ftypM4A "), "audio/mp4"},
		"webm":      {[]byte{0x1A, 0x45, 0xDF, 0xA3, 0x01}, "audio/webm"},
		"text":      {[]byte("hello"), ""},
		"empty":     {nil, ""},
	} {
		assert.Equal(t, c.want, payload.SniffMedia(c.data), name)
	}
	assert.Equal(t, "mp3", payload.AudioFormat("audio/mpeg"))
	assert.Equal(t, "wav", payload.AudioFormat("audio/x-wav"))
	assert.Equal(t, "", payload.AudioFormat("image/png"))
}

// audio(bytes) reads a WAV file; audio operations take one as audio.
func TestAudioOfAWAVFile(t *testing.T) {
	samples := make([]byte, 2*1600) // 0.1 s, 16-bit mono at 16 kHz
	wavEvent, err := streams.NewGenericEvent(context.Background(),
		payload.WAV(payload.NewPCM(samples, 16000, 16, 1, "lpcm")), "", "", map[string]string{"Content-Type": "audio/wav"}, nil, 200)
	require.NoError(t, err)
	assert.Equal(t, int64(16000), evalOver(t, wavEvent, "audio(body).sample_rate"))
	assert.InDelta(t, 0.1, evalOver(t, wavEvent, "audio(body).duration"), 1e-9)
	assert.Equal(t, int64(1600), evalOver(t, wavEvent, "audio(body).frames"))
	audio, _ := audioEvent(t, 10)
	assert.Equal(t, int64(16000), evalOver(t, audio, "audio(body).sample_rate"), "an audio buffer is itself")
	assert.Contains(t, evalError(t, jsonEvent(t, `{}`), `audio(b"RIFF")`), "not a WAV file")
	assert.Contains(t, evalError(t, jsonEvent(t, `{"a": 1}`), `audio(body.a)`), "must be an audio buffer")
}
