// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/expr"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The examples that exist in two versions: pipeline.yaml with templates and
// pipeline-expr.yaml with CEL expressions.
var exprExamples = []string{"label_replacement", "detections_consensus"}

// mappingSamples are bodies the mappings of the examples are applied to, by
// example, node and direction. They have the shape of what the example
// services exchange, for several, one and no detections: a template that
// extracts a list with a wildcard used to yield a bare value for one match.
var mappingSamples = map[string][]string{
	"label_replacement/image-cropper/input": {
		`{"image_b64": "aW1hZ2U=", "count": 2,
		"detections": [{"label": "dog", "confidence": 0.91, "bbox": [10, 20, 110, 220]}, {"label": "dog", "confidence": 0.78, "bbox": [200, 40, 320, 260]}]}`,
		`{"image_b64": "aW1hZ2U=", "count": 1, "detections": [{"label": "dog", "confidence": 0.91, "bbox": [10, 20, 110, 220]}]}`,
		`{"image_b64": "aW1hZ2U=", "count": 0, "detections": []}`,
	},
	"label_replacement/image-cropper/output": {
		`{"status": "ok", "count": 2, "original_image_b64": "aW1hZ2U=",
		"classification_metadata": [{"index": 0, "label": "dog", "bbox": [10, 20, 110, 220]}, {"index": 1, "label": "dog", "bbox": [200, 40, 320, 260]}],
		"classification_inputs": [{"index": 0, "image_b64": "Y3JvcDA="}, {"index": 1, "image_b64": "Y3JvcDE="}]}`,
		`{"status": "ok", "count": 1, "original_image_b64": "aW1hZ2U=",
		"classification_metadata": [{"index": 0, "label": "dog", "bbox": [10, 20, 110, 220]}],
		"classification_inputs": [{"index": 0, "image_b64": "Y3JvcDA="}]}`,
		`{"status": "ok", "count": 0, "original_image_b64": "aW1hZ2U=", "classification_metadata": [], "classification_inputs": []}`,
	},
	"label_replacement/dog-breed-classifier/input": {
		`{"status": "ok", "count": 2, "original_image_b64": "aW1hZ2U=",
		"detections": [{"index": 0, "label": "dog"}, {"index": 1, "label": "dog"}],
		"crops_b64": ["Y3JvcDA=", "Y3JvcDE="]}`,
		`{"status": "ok", "count": 1, "original_image_b64": "aW1hZ2U=", "detections": [{"index": 0, "label": "dog"}], "crops_b64": ["Y3JvcDA="]}`,
	},
	"detections_consensus/detector-b/input": {
		`{"model": "yolov8n.pt", "count": 1, "image_b64": "aW1hZ2U=",
		"detections": [{"label": "dog", "confidence": 0.91, "bbox": [10, 20, 110, 220]}]}`,
		`{"model": "yolov8n.pt", "count": 0, "image_b64": "aW1hZ2U=", "detections": []}`,
	},
	"detections_consensus/detector-b/output": {
		`{"model": "yolov8s.pt", "count": 1, "image_b64": "aW1hZ2U=",
		"detections": [{"label": "dog", "confidence": 0.88, "bbox": [12, 18, 108, 224]}],
		"passthrough": {"model_a": "yolov8n.pt", "detections_a": [{"label": "dog", "confidence": 0.91, "bbox": [10, 20, 110, 220]}]}}`,
		`{"model": "yolov8s.pt", "count": 0, "image_b64": "aW1hZ2U=", "detections": [],
		"passthrough": {"model_a": "yolov8n.pt", "detections_a": []}}`,
	},
}

func readExample(t testing.TB, example, file string) *model.Graph {
	t.Helper()
	reader, err := model.NewReader()
	require.NoError(t, err)
	f, err := os.Open("../../examples/" + example + "/" + file)
	require.NoError(t, err)
	defer f.Close()
	graph, err := reader.ReadYAML(f)
	require.NoError(t, err)
	return graph
}

// serviceSpecs returns the spec of every service node of a graph, by name.
func serviceSpecs(node *model.Node, into map[string]map[string]any) map[string]map[string]any {
	if node.Type == model.Service {
		into[node.Name] = node.Config.Spec
	}
	for i := range node.Nodes {
		serviceSpecs(&node.Nodes[i], into)
	}
	return into
}

func jsonBody(t testing.TB, body string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	require.NoError(t, err)
	return ev
}

// The expression version of an example is a valid graph and maps the same
// bodies to the same JSON as the template version, so the services receive
// and return the same data with either.
func TestExamples_ExpressionsMatchTemplates(t *testing.T) {
	t.Cleanup(func() { expr.SetCostLimit(0) })
	for _, example := range exprExamples {
		t.Run(example, func(t *testing.T) {
			withTemplates := readExample(t, example, "pipeline.yaml")
			withExprs := readExample(t, example, "pipeline-expr.yaml")
			_, err := NewApp(*withTemplates)
			require.NoError(t, err, "the template version must stay valid")
			_, err = NewApp(*withExprs)
			require.NoError(t, err, "the expression version must be valid")

			templates := serviceSpecs(withTemplates.Flow, map[string]map[string]any{})
			exprs := serviceSpecs(withExprs.Flow, map[string]map[string]any{})
			require.Len(t, exprs, len(templates))

			compared := 0
			for name, spec := range templates {
				for _, direction := range []string{"input", "output"} {
					templateText, _ := spec[direction+"_template"].(string)
					exprText, _ := exprs[name][direction+"_expr"].(string)
					if templateText == "" {
						assert.Empty(t, exprText, "%s has no %s template, so no %s expression is expected", name, direction, direction)
						continue
					}
					require.NotEmpty(t, exprText, "%s: %s_expr is missing", name, direction)
					assert.NotContains(t, exprs[name], direction+"_template")
					samples := mappingSamples[example+"/"+name+"/"+direction]
					require.NotEmpty(t, samples, "no sample for %s/%s/%s", example, name, direction)

					tmpl, err := util.BuildTemplate(templateText, name)
					require.NoError(t, err)
					program, err := expr.Compile(exprText)
					require.NoError(t, err)
					for i, sample := range samples {
						fromTemplate, err := util.ConvertBody([]byte(sample), tmpl)
						require.NoError(t, err)
						fromExpr, contentType, err := program.EvalEvent(jsonBody(t, sample))
						require.NoError(t, err)

						assert.Equal(t, expr.ContentTypeJSON, contentType)
						assert.JSONEq(t, string(fromTemplate), string(fromExpr), "%s %s, sample %d", name, direction, i)
						compared++
					}
				}
			}
			assert.NotZero(t, compared)
		})
	}
}

// The classifiers of the examples take the crops as a list, whatever their
// number. A template extracting them with a wildcard ("$.x[*].image_b64")
// produced a bare string for exactly one crop, which the classifier refused.
func TestExamples_CropsAreAListForAnyNumberOfDetections(t *testing.T) {
	crops := func(field string, n int) string {
		items := make([]map[string]any, n)
		for i := range items {
			items[i] = map[string]any{"index": i, "image_b64": fmt.Sprintf("crop%d", i)}
		}
		body, err := json.Marshal(map[string]any{"status": "ok", "count": n, "original_image_b64": "aW1hZ2U=",
			"classification_metadata": []any{}, field: items})
		require.NoError(t, err)
		return string(body)
	}
	for example, field := range map[string]string{
		"label_replacement":         "classification_inputs",
		"object_detection_workflow": "saved_images",
	} {
		graph := readExample(t, example, "pipeline.yaml")
		_, err := NewApp(*graph)
		require.NoError(t, err, example)
		spec := serviceSpecs(graph.Flow, map[string]map[string]any{})["image-cropper"]
		tmpl, err := util.BuildTemplate(spec["output_template"].(string), example)
		require.NoError(t, err)
		for n := range 4 {
			out, err := util.ConvertBody([]byte(crops(field, n)), tmpl)
			require.NoError(t, err)
			var mapped struct {
				Crops any `json:"crops_b64"`
			}
			require.NoError(t, json.Unmarshal(out, &mapped), "%s, %d crops: %s", example, n, out)
			list, isList := mapped.Crops.([]any)
			require.True(t, isList, "%s, %d crops: crops_b64 is %T, not a list: %s", example, n, mapped.Crops, out)
			require.Len(t, list, n, example)
			for i, crop := range list {
				assert.Equal(t, fmt.Sprintf("crop%d", i), crop)
			}
		}
	}
}

// benchmarkSample returns the response of the image cropper of the
// label_replacement example for an image of imageBytes bytes with crops
// detections.
func benchmarkSample(imageBytes, crops int) string {
	image := base64.StdEncoding.EncodeToString(make([]byte, imageBytes))
	crop := base64.StdEncoding.EncodeToString(make([]byte, imageBytes/10))
	metadata := make([]map[string]any, crops)
	inputs := make([]map[string]any, crops)
	for i := range crops {
		metadata[i] = map[string]any{"index": i, "label": "dog", "confidence": 0.9, "bbox": []int{10, 20, 110, 220}}
		inputs[i] = map[string]any{"index": i, "image_b64": crop}
	}
	body, _ := json.Marshal(map[string]any{
		"status": "ok", "count": crops, "original_image_b64": image,
		"classification_metadata": metadata, "classification_inputs": inputs,
	})
	return string(body)
}

// BenchmarkMapping compares an output template of the label_replacement
// example with the expression that replaces it, on a response carrying a
// 100 KB image and five crops.
func BenchmarkMapping(b *testing.B) {
	templates := serviceSpecs(readExample(b, "label_replacement", "pipeline.yaml").Flow, map[string]map[string]any{})
	exprs := serviceSpecs(readExample(b, "label_replacement", "pipeline-expr.yaml").Flow, map[string]map[string]any{})
	sample := []byte(benchmarkSample(100_000, 5))

	b.Run("template", func(b *testing.B) {
		tmpl, err := util.BuildTemplate(templates["image-cropper"]["output_template"].(string), "output")
		require.NoError(b, err)
		b.SetBytes(int64(len(sample)))
		b.ReportAllocs()
		for b.Loop() {
			if _, err := util.ConvertBody(sample, tmpl); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("expr", func(b *testing.B) {
		program, err := expr.Compile(exprs["image-cropper"]["output_expr"].(string))
		require.NoError(b, err)
		ev := jsonBody(b, string(sample))
		b.SetBytes(int64(len(sample)))
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := program.EvalEvent(ev); err != nil {
				b.Fatal(err)
			}
		}
	})
	// A condition over the same body, as a switch evaluates it.
	b.Run("condition/jsonpath", func(b *testing.B) {
		condition, err := util.BuildJSONPathExpression(util.NormalizeJSONPath(`$.count > 3`))
		require.NoError(b, err)
		ev := jsonBody(b, string(sample))
		b.ReportAllocs()
		for b.Loop() {
			if res, err := util.EvaluateJSONPathOnExpr(ev, condition); err != nil || len(res) == 0 {
				b.Fatal(res, err)
			}
		}
	})
	b.Run("condition/when", func(b *testing.B) {
		program, err := expr.CompileCondition(`body.count > 3`)
		require.NoError(b, err)
		ev := jsonBody(b, string(sample))
		b.ReportAllocs()
		for b.Loop() {
			if ok, err := program.EvalBool(ev.GetContext(), expr.EventVars(ev)); err != nil || !ok {
				b.Fatal(ok, err)
			}
		}
	})
}

// The benchmark sample has the shape of the mapping sample it stands for.
func TestBenchmarkSampleShape(t *testing.T) {
	var small, sample map[string]any
	require.NoError(t, json.Unmarshal([]byte(benchmarkSample(100, 2)), &small))
	require.NoError(t, json.Unmarshal([]byte(mappingSamples["label_replacement/image-cropper/output"][0]), &sample))
	for key := range sample {
		assert.Contains(t, small, key)
	}
	assert.True(t, strings.HasPrefix(benchmarkSample(100, 2), "{"))
}
