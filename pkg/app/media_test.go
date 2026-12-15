// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/mjpeg"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mediaNode(indent, name, spec string) string {
	pad := strings.Repeat(" ", len(indent))
	out := fmt.Sprintf("%stype: service\n%sname: %s\n%sconfig:\n%s  kind: media\n%s  spec:\n", indent, pad, name, pad, pad, pad)
	for _, line := range strings.Split(strings.TrimRight(spec, "\n"), "\n") {
		out += pad + "    " + line + "\n"
	}
	return out
}

// The graph crops the detections itself: the picture the caller sent is kept
// as a part, a detector answers with boxes, a media node cuts them out, and
// the classifier receives the crops next to the detections. No service
// exists only to crop.
func TestMediaNodeCropsDetectionsInAGraph(t *testing.T) {
	picture := sampleJPEG(t, 80, 60)
	detector := jsonService(`{"detections": [
		{"label": "dog", "score": 0.9, "box": {"xmin": 4, "ymin": 6, "xmax": 44, "ymax": 36}},
		{"label": "cat", "score": 0.2, "box": {"xmin": 0, "ymin": 0, "xmax": 10, "ymax": 10}},
		{"label": "dog", "score": 0.7, "box": {"xmin": 50, "ymin": 20, "xmax": 90, "ymax": 70}}]}`)
	defer detector.Close()
	var received atomic.Value
	classifier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received.Store(string(body))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"breeds": ["beagle", "collie"]}`)
	}))
	defer classifier.Close()

	flowYAML := "  type: sequence\n  nodes:\n" +
		transformNode("  - ", "keep-image", "parts:\n  image: 'body'\n") +
		httpNode("  - ", "detect", detector.URL, "") +
		transformNode("  - ", "confident", "expr: 'with(body, \"detections\", body.detections.filter(d, d.score > 0.5))'\n") +
		mediaNode("  - ", "crop", "input: 'parts.image'\nops:\n  - crop:\n      boxes: 'body.detections.map(d, d.box)'\n  - encode: {quality: 95}\noutput_part: crops\n") +
		httpNode("  - ", "classify", classifier.URL,
			"input_expr: '{\"images_b64\": parts.crops, \"detections\": body.detections}'\n"+
				"output_expr: '{\"labels\": body.breeds, \"crops\": size(parts.crops)}'\n")
	port := startYAML(t, syncGraph(flowYAML))

	r := postTo(t, port, string(picture), map[string]string{"Content-Type": "image/jpeg"})
	require.Equal(t, http.StatusOK, r.status, r.body)
	assert.JSONEq(t, `{"labels": ["beagle", "collie"], "crops": 2}`, r.body)

	var sent struct {
		Images     []string         `json:"images_b64"`
		Detections []map[string]any `json:"detections"`
	}
	require.NoError(t, json.Unmarshal([]byte(received.Load().(string)), &sent))
	require.Len(t, sent.Images, 2)
	require.Len(t, sent.Detections, 2)
	sizes := [][2]int{}
	for _, encoded := range sent.Images {
		data, err := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, err)
		crop, err := jpeg.Decode(bytes.NewReader(data))
		require.NoError(t, err)
		sizes = append(sizes, [2]int{crop.Bounds().Dx(), crop.Bounds().Dy()})
	}
	assert.Equal(t, [][2]int{{40, 30}, {30, 40}}, sizes, "the second box is cut to the picture")

	// A picture that cannot be decoded fails the event at the media node,
	// and the classifier is not called for it.
	received.Store("")
	r = postTo(t, port, "not a picture", map[string]string{"Content-Type": "image/jpeg"})
	assert.Equal(t, http.StatusUnprocessableEntity, r.status)
	assert.Contains(t, r.body, `node \"crop\": ops[0] (crop)`)
	assert.Empty(t, received.Load())
}

// A node that may drop events (audio without speech) is refused where every
// event must be answered.
func TestDroppingNodeIsRefusedWhereEveryEventNeedsAnAnswer(t *testing.T) {
	newApp := func(y string) error {
		reader, err := model.NewReader()
		require.NoError(t, err)
		graph, err := reader.ReadYAML(strings.NewReader(y))
		require.NoError(t, err)
		_, err = NewApp(*graph)
		return err
	}
	vad := mediaNode("  - ", "speech-only", "ops:\n  - resample: {rate: 16000}\n  - vad\n")
	other := mediaNode("  - ", "other", "ops:\n  - resample: {rate: 16000}\n")
	input := "input:\n  kind: http\n  spec:\n    port: 0\n"
	output := "output:\n  kind: ignore\n"

	// A graph that replies to its caller.
	err := newApp(input + "flow:\n  type: sequence\n  nodes:\n" + vad)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `node "speech-only" may drop events`)
	assert.Contains(t, err.Error(), "replies to its caller")

	// With an output the graph does not reply: the node is fine.
	require.NoError(t, newApp(input+output+"flow:\n  type: sequence\n  nodes:\n"+vad+other))

	// In the branch of an ensemble it is refused even then.
	indent := func(node string) string {
		return "    " + strings.ReplaceAll(strings.TrimRight(node, "\n"), "\n", "\n    ") + "\n"
	}
	err = newApp(input + output + "flow:\n  type: sequence\n  nodes:\n" +
		"  - type: ensemble\n    config:\n      spec:\n        merge_mode: concat\n    nodes:\n" + indent(other) + indent(vad))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot be in the branch of an ensemble")

	// A media node without such an operation is fine anywhere.
	require.NoError(t, newApp(input+"flow:\n  type: sequence\n  nodes:\n"+other))
}

// The example pipelines that use the media node are valid graphs.
func TestExamples_MediaPipelinesAreValid(t *testing.T) {
	for _, path := range []string{
		"label_replacement/pipeline-media.yaml",
		"video-anonymization/anonymization-pipeline-media.yaml",
		"asr/pipeline_media.yaml",
	} {
		example, file, _ := strings.Cut(path, "/")
		_, err := NewApp(*readExample(t, example, file))
		assert.NoError(t, err, path)
	}
}
