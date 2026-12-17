// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"testing"
)

func TestEncodeMultipartForm(t *testing.T) {
	body, contentType, err := EncodeMultipartForm([]FormPart{
		{Name: "model", Text: "whisper-1"},
		{Name: "file", File: []byte("RIFF....WAVE"), Filename: "audio.wav", ContentType: "audio/wav"},
		{Name: "timestamp_granularities[]", Text: "word"},
		{Name: "timestamp_granularities[]", Text: "segment"},
		{Name: `odd "name"`, Text: ""},
		{Name: "blob", File: []byte{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		t.Fatalf("content type %q: %v", contentType, err)
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	type field struct{ name, filename, contentType, value string }
	var got []field
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		value, _ := io.ReadAll(part)
		got = append(got, field{part.FormName(), part.FileName(), part.Header.Get("Content-Type"), string(value)})
	}
	want := []field{
		{"model", "", "", "whisper-1"},
		{"file", "audio.wav", "audio/wav", "RIFF....WAVE"},
		{"timestamp_granularities[]", "", "", "word"},
		{"timestamp_granularities[]", "", "", "segment"},
		{`odd "name"`, "", "", ""},
		{"blob", "blob", "application/octet-stream", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d parts: %+v", len(got), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("part %d: got %+v, want %+v", i, got[i], want[i])
		}
	}

	if _, _, err := EncodeMultipartForm([]FormPart{{Text: "x"}}); err == nil {
		t.Error("a field without a name is refused")
	}
}
