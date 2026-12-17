// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package rtsp

import (
	"bytes"
	"context"
	"image/jpeg"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// The frame of an H.264 stream is emitted decoded: the event carries it as
// an image part, and its body is the JPEG the source used to produce, at the
// configured quality, encoded only when the body is read.
func TestFrameEvent_IsEncodedOnDemand(t *testing.T) {
	const width, height = 64, 48
	yuv := make([]byte, width*height*3/2)
	for i := range yuv {
		yuv[i] = byte(i)
	}
	frame, err := payload.NewI420Image(yuv, width, height, 60)
	if err != nil {
		t.Fatal(err)
	}
	var ev streams.Event = NewRTSPFrameEvent(context.Background(), frame, 12, "rtsp://cam/live")
	ev = streams.Admit(ev).(streams.Event)

	if streams.MainPart(ev) != frame || payload.ImageOf(ev) != frame {
		t.Fatal("the event does not carry the frame as its content")
	}
	if ev.GetContentType() != "image/jpeg" || ev.GetHeader("X-Frame-Number") != "12" || ev.GetID() == "" {
		t.Fatalf("content type %q, frame %q, id %q", ev.GetContentType(), ev.GetHeader("X-Frame-Number"), ev.GetID())
	}
	if origin := ev.GetOrigin(); origin == nil || origin.Header("X-Source-URL") != "rtsp://cam/live" {
		t.Fatalf("origin: %+v", origin)
	}
	if frame.IsEncoded() {
		t.Fatal("creating and admitting the event must not encode the frame")
	}

	body := ev.GetBody()
	decoded, err := jpeg.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("the body is not a JPEG: %v", err)
	}
	if decoded.Bounds().Dx() != width || decoded.Bounds().Dy() != height {
		t.Fatalf("decoded size %v", decoded.Bounds())
	}
	if again := ev.GetBody(); &again[0] != &body[0] {
		t.Fatal("the frame is encoded once")
	}

	// The same bytes as the source produced before, when it encoded every
	// frame itself.
	before, err := EncodeFrameToJPEG(yuv, width, height, 60)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, body) {
		t.Fatal("the body differs from the JPEG the source used to emit")
	}

	// A node's result derived from the frame event keeps its ID and origin.
	derived, err := streams.Derive(ev).WithBody([]byte(`{}`)).Build()
	if err != nil {
		t.Fatal(err)
	}
	if derived.GetID() != ev.GetID() || derived.GetOrigin() != ev.GetOrigin() {
		t.Fatal("a derived event must continue the frame event")
	}
}

// A JPEG frame (an MJPEG stream) is an image part too, passed on as it is.
func TestVideoEvent_JPEGIsAnImagePart(t *testing.T) {
	data := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	ev := NewRTSPVideoEvent(context.Background(), data, 1, "rtsp://cam/live")
	image, ok := streams.MainPart(ev).(*payload.Image)
	if !ok {
		t.Fatalf("expected an image part, got %T", streams.MainPart(ev))
	}
	if !image.IsEncoded() || image.IsDecoded() {
		t.Fatal("a JPEG frame is encoded and not decoded")
	}
	if body := ev.GetBody(); &body[0] != &data[0] {
		t.Fatal("the JPEG must be passed on as it is")
	}
}

// Audio is an audio part carrying the format the headers report.
func TestAudioEvent_IsAnAudioPart(t *testing.T) {
	pcm := make([]byte, 3200)
	ev := NewRTSPAudioEvent(context.Background(), pcm, "rtsp://cam/live", "g711-ulaw", 8000, 16, 1)
	audio, ok := streams.MainPart(ev).(*payload.Audio)
	if !ok {
		t.Fatalf("expected an audio part, got %T", streams.MainPart(ev))
	}
	if audio.SampleRate() != 8000 || audio.BitDepth() != 16 || audio.Channels() != 1 || audio.Codec() != "g711-ulaw" || audio.Frames() != 1600 {
		t.Fatalf("unexpected format: %d Hz, %d bit, %d ch, %q, %d frames", audio.SampleRate(), audio.BitDepth(), audio.Channels(), audio.Codec(), audio.Frames())
	}
	body, _ := audio.Bytes()
	if &body[0] != &ev.GetBody()[0] {
		t.Fatal("the part and the body are the same samples")
	}
	if ev.GetContentType() != AudioContentType || ev.GetHeader("X-Audio-Sample-Rate") != "8000" {
		t.Fatalf("content type %q, rate %q", ev.GetContentType(), ev.GetHeader("X-Audio-Sample-Rate"))
	}
}
