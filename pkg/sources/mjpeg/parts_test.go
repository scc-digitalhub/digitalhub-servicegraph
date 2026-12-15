// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package mjpeg

import (
	"context"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// A frame is an image part: the JPEG is passed on as it is, and decoded only
// if a node works on its pixels.
func TestMJPEGEvent_IsAnImagePart(t *testing.T) {
	data := []byte{0xFF, 0xD8, 0xFF, 0xE0}
	ev := NewMJPEGEvent(context.Background(), data, 3, "http://cam/stream")
	image, ok := streams.MainPart(ev).(*payload.Image)
	if !ok {
		t.Fatalf("expected an image part, got %T", streams.MainPart(ev))
	}
	if payload.ImageOf(ev) != image {
		t.Fatal("the image of the event is its part")
	}
	if !image.IsEncoded() || image.IsDecoded() {
		t.Fatal("a JPEG frame is encoded and not decoded")
	}
	if body := ev.GetBody(); &body[0] != &data[0] {
		t.Fatal("the JPEG must be passed on as it is")
	}
	if ev.GetContentType() != "image/jpeg" || ev.GetHeader("X-Frame-Number") != "3" {
		t.Fatalf("content type %q, frame %q", ev.GetContentType(), ev.GetHeader("X-Frame-Number"))
	}
}
