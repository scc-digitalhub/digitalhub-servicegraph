// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sampleJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{byte(x), byte(y), 90, 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

// The image a caller sends is kept as a named part, travels past a detector
// that answers JSON, and is used again after it: sent to a second service
// next to the detections, and described from its header, without the first
// service having to pass it through.
func TestNamedPartTravelsThroughASequence(t *testing.T) {
	picture := sampleJPEG(t, 48, 32)

	var detectorGot atomic.Value
	detector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		detectorGot.Store(r.Header.Get("Content-Type") + " " + fmt.Sprint(len(body)))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"detections": [{"label": "dog", "bbox": [1, 2, 30, 20]}]}`)
	}))
	defer detector.Close()
	var cropperGot atomic.Value
	cropper := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cropperGot.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"crops": 1}`)
	}))
	defer cropper.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep-image", "parts:\n  image: 'body'\n") +
		httpNode("  - ", "detect", detector.URL, "") +
		httpNode("  - ", "crop", cropper.URL,
			"input_expr: '{\"image_b64\": parts.image, \"boxes\": body.detections.map(d, d.bbox)}'\n"+
				"output_expr: '{\"crops\": body.crops, \"width\": parts.image.width, \"height\": parts.image.height}'\n")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, string(picture), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"crops": 1, "width": 48, "height": 32}`, r.body)

	assert.Equal(t, fmt.Sprintf("image/jpeg %d", len(picture)), detectorGot.Load(), "the detector receives the picture as it was sent")
	var sent struct {
		Image string  `json:"image_b64"`
		Boxes [][]int `json:"boxes"`
	}
	require.NoError(t, json.Unmarshal([]byte(cropperGot.Load().(string)), &sent))
	assert.Equal(t, [][]int{{1, 2, 30, 20}}, sent.Boxes)
	assert.Equal(t, base64.StdEncoding.EncodeToString(picture), sent.Image, "the cropper receives the same picture, not a re-encoded one")
}

// The parts an event has when it enters an ensemble are still there after
// the join, and a switch can route on them.
func TestNamedPartSurvivesEnsembleAndSwitch(t *testing.T) {
	first := jsonService(`{"label": "dog"}`)
	defer first.Close()
	second := jsonService(`{"label": "cat"}`)
	defer second.Close()
	wide := namedService("wide", nil)
	defer wide.Close()
	tall := namedService("tall", nil)
	defer tall.Close()

	ensemble := "  - type: ensemble\n    name: vote\n    config:\n      spec:\n        merge_mode: expr\n" +
		"        expr: '{\"labels\": results.map(r, r.label)}'\n    nodes:\n" +
		httpNode("    - ", "a", first.URL, "") + httpNode("    - ", "b", second.URL, "")
	route := "  - type: switch\n    name: by-shape\n    nodes:\n" +
		"    - type: service\n      name: wide\n      when: 'parts.image.width >= parts.image.height && size(body.labels) == 2'\n" +
		"      config:\n        kind: http\n        spec:\n          url: " + wide.URL + "\n" +
		"    - type: service\n      name: tall\n      config:\n        kind: http\n        spec:\n          url: " + tall.URL + "\n"
	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep-image", "parts:\n  image: 'body'\n") + ensemble + route
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, string(sampleJPEG(t, 40, 20)), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, "wide", r.body)

	r = postTo(t, port, string(sampleJPEG(t, 20, 40)), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.Equal(t, "tall", r.body)

	// A body that is not an image where the expression expects one fails
	// the event: reading the size of what is not an image is an error.
	r = postTo(t, port, "not an image", map[string]string{"Content-Type": "image/jpeg"})
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, "when")
}
