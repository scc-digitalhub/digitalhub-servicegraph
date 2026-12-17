// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// upload is what a stand-in for a transcription server received.
type upload struct {
	path        string
	contentType string
	fields      map[string][]string
	filename    string
	fileType    string
	file        []byte
}

// transcriber answers every upload with the given content type and body,
// and records what it received.
func transcriber(t *testing.T, contentType, answer string) (*httptest.Server, func() upload) {
	t.Helper()
	var mu sync.Mutex
	var last upload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseMultipartForm(1<<20))
		got := upload{path: r.URL.Path, contentType: r.Header.Get("Content-Type"), fields: r.MultipartForm.Value}
		if files := r.MultipartForm.File["file"]; len(files) == 1 {
			got.filename = files[0].Filename
			got.fileType = files[0].Header.Get("Content-Type")
			f, err := files[0].Open()
			require.NoError(t, err)
			got.file, _ = io.ReadAll(f)
			f.Close()
		}
		mu.Lock()
		last = got
		mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(server.Close)
	return server, func() upload {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
}

func audioEvent(t *testing.T, audio *payload.Audio) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(audio).Build()
	require.NoError(t, err)
	return ev
}

// An audio buffer is uploaded as a WAV file, with the other fields of the
// request as text fields; a list is a repeated field.
func TestTranscriptionOfAnAudioBuffer(t *testing.T) {
	server, received := transcriber(t, "application/json", testdata(t, "transcription-speaches.json"))
	n := nodeFor(t, `
base_url: `+server.URL+`/v1
operation: transcription
model: Systran/faster-whisper-small
params:
  language: de
  temperature: 0
  timestamp_granularities: [segment, word]
param_exprs:
  file: body
output: text
`)
	audio := payload.NewPCM(make([]byte, 3200), 16000, 16, 1, "lpcm")
	result := n.process(audioEvent(t, audio))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Hello, on which days is the library open, and until what time?", string(result.GetBody()))
	assert.Equal(t, "text/plain; charset=utf-8", result.GetContentType())

	got := received()
	assert.Equal(t, "/v1/audio/transcriptions", got.path)
	assert.Contains(t, got.contentType, "multipart/form-data; boundary=")
	assert.Equal(t, "audio.wav", got.filename)
	assert.Equal(t, "audio/wav", got.fileType)
	assert.Equal(t, payload.WAV(audio), got.file)
	assert.Equal(t, []string{"Systran/faster-whisper-small"}, got.fields["model"])
	assert.Equal(t, []string{"de"}, got.fields["language"])
	assert.Equal(t, []string{"0"}, got.fields["temperature"])
	assert.Equal(t, []string{"segment", "word"}, got.fields["timestamp_granularities[]"])
}

// Bytes are uploaded as the file they are, named by their format; the
// answer asked as text is the text.
func TestTranscriptionOfFiles(t *testing.T) {
	server, received := transcriber(t, "text/plain; charset=utf-8", "Hello there.\n")
	spec := "base_url: " + server.URL + "\noperation: translation\nmodel: whisper-1\nparams: {response_format: text}\nparam_exprs: {file: body}\n"

	mp3 := append([]byte("ID3\x04\x00\x00"), make([]byte, 32)...)
	result := nodeFor(t, spec+"output: text\noutput_expr: '{\"text\": body.trim()}'\n").process(event(t, mp3, "audio/mpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, `{"text": "Hello there."}`, string(result.GetBody()))
	assert.Equal(t, "/audio/translations", received().path)
	assert.Equal(t, "audio.mp3", received().filename)
	assert.Equal(t, mp3, received().file)

	// output: response is the text as the service gave it.
	result = nodeFor(t, spec).process(event(t, mp3, "audio/mpeg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "Hello there.\n", string(result.GetBody()))
	assert.Equal(t, "text/plain; charset=utf-8", result.GetContentType())

	// Bytes the node does not recognise take the type of the event.
	result = nodeFor(t, spec).process(event(t, []byte{1, 2, 3, 4}, "audio/ogg"))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "audio.ogg", received().filename)

	// The WAV file of a media node (its wav operation) is a file too.
	wav := payload.NewRaw(payload.WAV(payload.NewPCM(make([]byte, 64), 8000, 16, 1, "lpcm")), payload.ContentTypeWAV)
	ev, err := streams.NewGenericEventBuilder(context.Background()).WithMainPart(wav).Build()
	require.NoError(t, err)
	result = nodeFor(t, spec).process(ev)
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, "audio.wav", received().filename)

	for body, problem := range map[string]string{
		"\x01\x02\x03": "not recognised",
	} {
		result := nodeFor(t, spec).process(event(t, []byte(body), "application/octet-stream"))
		assert.Equal(t, 422, result.GetStatus())
		assert.Contains(t, string(result.GetBody()), problem)
	}
	result = nodeFor(t, spec).process(jsonEvent(t, `"just text"`))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "file must be audio")
	result = nodeFor(t, spec).process(jsonEvent(t, `[[1]]`))
	assert.Equal(t, 422, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "file must be one audio file, not a list")
}

// Speech: a JSON request, audio as the result, as it is or as a named part.
func TestSpeech(t *testing.T) {
	audio := append([]byte("ID3\x04\x00\x00"), make([]byte, 64)...)
	// Speaches answers with audio/mp3, a name of its own for audio/mpeg:
	// the content type of the answer is kept as it is.
	var mu sync.Mutex
	var request map[string]any
	var accept string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		_ = json.Unmarshal(data, &request)
		accept = r.Header.Get("Accept")
		mu.Unlock()
		w.Header().Set("Content-Type", "audio/mp3")
		_, _ = w.Write(audio)
	}))
	defer server.Close()
	n := nodeFor(t, `
base_url: `+server.URL+`/v1
operation: speech
model: kokoro
params: {voice: af_heart, response_format: mp3}
param_exprs: {input: body.answer}
`)
	result := n.process(jsonEvent(t, `{"answer": "We open at nine."}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.Equal(t, audio, result.GetBody())
	assert.Equal(t, "audio/mp3", result.GetContentType())
	mu.Lock()
	assert.Equal(t, map[string]any{"model": "kokoro", "voice": "af_heart", "response_format": "mp3", "input": "We open at nine."}, request)
	assert.Empty(t, accept, "a speech request does not ask for JSON")
	mu.Unlock()

	// As a part next to the text it says.
	n = nodeFor(t, "base_url: "+server.URL+"\noperation: speech\nmodel: kokoro\nparams: {voice: v}\nparam_exprs: {input: body.answer}\noutput_part: voice\n")
	result = n.process(jsonEvent(t, `{"answer": "We open at nine."}`))
	require.Equal(t, 200, result.GetStatus(), string(result.GetBody()))
	assert.JSONEq(t, `{"answer": "We open at nine."}`, string(result.GetBody()))
	part := streams.NamedParts(result)["voice"]
	require.NotNil(t, part)
	data, _ := part.Bytes()
	assert.Equal(t, audio, data)
	assert.Equal(t, "audio/mp3", part.ContentType())
}

// A speech answer that is not audio is the service's failure.
func TestSpeechThatIsNotAudio(t *testing.T) {
	svc := newService(t, 200, `{"status": "queued"}`)
	n := nodeFor(t, "base_url: "+svc.URL+"\noperation: speech\nmodel: m\nparams: {voice: v, input: hi}\n")
	result := n.process(jsonEvent(t, `{}`))
	assert.Equal(t, 502, result.GetStatus())
	assert.Contains(t, string(result.GetBody()), "not audio")
}
