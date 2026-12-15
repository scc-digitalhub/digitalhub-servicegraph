// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package flow

import (
	"context"
	"net/http"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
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
