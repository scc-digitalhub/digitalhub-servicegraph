// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

func jsonResult(t *testing.T, body string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), []byte(body), "", "", map[string]string{"Content-Type": "application/json"}, nil, 200)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestMergeFunctionFromSpec_Expr(t *testing.T) {
	merge := MergeFunctionFromSpec(map[string]any{"merge_mode": "expr", "expr": `{"sum": sum(results.map(r, r.n)), "count": size(results)}`})
	if merge == nil {
		t.Fatal("expected a merge function")
	}
	merged := merge([]any{jsonResult(t, `{"n": 1}`), jsonResult(t, `{"n": 2.5}`)})
	if merged.GetStatus() != 200 || string(merged.GetBody()) != `{"count":2,"sum":3.5}` {
		t.Fatalf("got %d %s", merged.GetStatus(), merged.GetBody())
	}
	if merged.GetContentType() != "application/json" {
		t.Fatalf("content type: %q", merged.GetContentType())
	}

	// An error among the results is the result of the merge.
	failed := streams.NewErrorEvent(context.Background(), context.Canceled, 503)
	if got := merge([]any{jsonResult(t, `{"n": 1}`), failed}); got != failed {
		t.Fatalf("expected the error event, got %d %s", got.GetStatus(), got.GetBody())
	}

	// An expression that fails makes the merge unprocessable.
	if got := merge([]any{jsonResult(t, `{"n": 1}`), jsonResult(t, `{"m": 2}`)}); got.GetStatus() != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d %s", got.GetStatus(), got.GetBody())
	}

	// An expression that does not compile is reported on every merge.
	broken := MergeFunctionFromSpec(map[string]any{"merge_mode": "expr", "expr": `results.`})
	if got := broken([]any{jsonResult(t, `{}`)}); got.GetStatus() != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d %s", got.GetStatus(), got.GetBody())
	}
}

func TestParseEnsembleSpec_Expr(t *testing.T) {
	spec, err := ParseEnsembleSpec(map[string]any{"merge_mode": "expr", "expr": `results[0]`})
	if err != nil {
		t.Fatal(err)
	}
	merged := spec.MergeFunction()([]any{jsonResult(t, `{"first": true}`), jsonResult(t, `{}`)})
	if string(merged.GetBody()) != `{"first":true}` {
		t.Fatalf("got %s", merged.GetBody())
	}
	for _, bad := range []map[string]any{
		{"merge_mode": "expr"},
		{"merge_mode": "expr", "expr": `results.`},
		{"merge_mode": "expr", "expr": `body`},
	} {
		if _, err := ParseEnsembleSpec(bad); err == nil {
			t.Errorf("%v must be rejected", bad)
		}
	}
}

// A part that is the whole result of the merge expression (the image one
// branch returned) is passed on as it is, not serialized; the errors of the
// merge name the ensemble.
func TestExprMerge_PartsAndName(t *testing.T) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	picture, err := streams.NewGenericEvent(context.Background(), encoded.Bytes(), "", "", map[string]string{"Content-Type": "image/png"}, nil, 200)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseEnsembleSpec(map[string]any{"merge_mode": "expr", "expr": `results[1].width > 0 ? results[1] : results[0]`})
	if err != nil {
		t.Fatal(err)
	}
	spec.Name = "vote"
	merged := spec.MergeFunction()([]any{jsonResult(t, `{}`), picture})
	img, ok := streams.MainPart(merged).(*payload.Image)
	if !ok || img.ContentType() != "image/png" || merged.GetContentType() != "image/png" {
		t.Fatalf("expected the image of the branch, got %T (%s)", streams.MainPart(merged), merged.GetContentType())
	}

	failed := spec.MergeFunction()([]any{jsonResult(t, `{}`), jsonResult(t, `{}`)})
	if failed.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(string(failed.GetBody()), `ensemble \"vote\": merge failed`) {
		t.Fatalf("got %d %s", failed.GetStatus(), failed.GetBody())
	}
}
