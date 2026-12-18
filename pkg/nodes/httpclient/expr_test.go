// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exprClient returns a node built from spec that calls a test server; the
// server records the request it receives and answers with reply.
func exprClient(t *testing.T, spec map[string]any, reply string, replyType string) (*HttpClient, *http.Request, *[]byte) {
	t.Helper()
	received := &http.Request{}
	body := &[]byte{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*received = *r
		*body, _ = io.ReadAll(r.Body)
		if replyType != "" {
			w.Header().Set("Content-Type", replyType)
		}
		w.Header().Set("X-Model", "v2")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(ts.Close)
	spec["url"] = ts.URL
	conf, err := parseConfiguration(spec)
	require.NoError(t, err)
	return NewHttpClient(*conf), received, body
}

func jsonRequest(t *testing.T, body string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), []byte(body), "http://graph/in?top_k=3", "POST",
		map[string]string{"Content-Type": "application/json", "X-Tenant": "acme"}, map[string]string{"top_k": "3"}, 200)
	require.NoError(t, err)
	return ev
}

func TestInputExpr(t *testing.T) {
	hc, received, body := exprClient(t, map[string]any{
		"input_expr": `{"boxes": body.detections.filter(d, d.score > 0.5).map(d, d.bbox), "tenant": headers["x-tenant"], "top_k": int(fields.top_k)}`,
	}, `{"ok": true}`, "application/json")

	out, _ := hc.call(jsonRequest(t, `{"detections": [{"score": 0.9, "bbox": [1, 2]}, {"score": 0.1, "bbox": [3, 4]}]}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"boxes": [[1, 2]], "tenant": "acme", "top_k": 3}`, string(*body))
	assert.Equal(t, "application/json", received.Header.Get("Content-Type"))
	assert.JSONEq(t, `{"ok": true}`, string(out.GetBody()))
}

// The content type of the request follows what the expression produces, and
// a configured Content-Type header still wins.
func TestInputExpr_ContentType(t *testing.T) {
	hc, received, body := exprClient(t, map[string]any{"input_expr": `body.text`}, "ok", "")
	out, _ := hc.call(jsonRequest(t, `{"text": "hello"}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "hello", string(*body))
	assert.Equal(t, "text/plain", received.Header.Get("Content-Type"))

	// Bytes do not say what they are: they are sent as bytes, not with the
	// content type of the event (JSON here), unless they are an image, which
	// says what it is in its header.
	hc, received, body = exprClient(t, map[string]any{"input_expr": `base64.decode(body.data)`}, "ok", "")
	out, _ = hc.call(jsonRequest(t, `{"data": "aGk="}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "hi", string(*body))
	assert.Equal(t, "application/octet-stream", received.Header.Get("Content-Type"))

	var picture bytes.Buffer
	require.NoError(t, png.Encode(&picture, image.NewGray(image.Rect(0, 0, 2, 2))))
	hc, received, body = exprClient(t, map[string]any{"input_expr": `base64.decode(body.image_b64)`}, "ok", "")
	out, _ = hc.call(jsonRequest(t, `{"image_b64": "`+base64.StdEncoding.EncodeToString(picture.Bytes())+`"}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, picture.Bytes(), *body)
	assert.Equal(t, "image/png", received.Header.Get("Content-Type"))

	hc, received, _ = exprClient(t, map[string]any{
		"input_expr": `base64.decode(body.data)`,
		"headers":    map[string]any{"Content-Type": "audio/wav"},
	}, "ok", "")
	out, _ = hc.call(jsonRequest(t, `{"data": "aGk="}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "audio/wav", received.Header.Get("Content-Type"), "headers still win")

	hc, received, _ = exprClient(t, map[string]any{
		"input_expr": `{"a": 1}`,
		"headers":    map[string]any{"content-type": "application/vnd.custom+json"},
	}, "ok", "")
	out, _ = hc.call(jsonRequest(t, `{}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, "application/vnd.custom+json", received.Header.Get("Content-Type"))
}

// An input expression can build a body for an event that has none.
func TestInputExpr_EventWithoutBody(t *testing.T) {
	hc, _, body := exprClient(t, map[string]any{"input_expr": `{"k": int(fields.top_k)}`}, "ok", "")
	ev, err := streams.NewGenericEvent(context.Background(), nil, "http://graph/in", "GET", nil, map[string]string{"top_k": "5"}, 200)
	require.NoError(t, err)
	out, _ := hc.call(ev)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"k": 5}`, string(*body))
}

func TestOutputExpr(t *testing.T) {
	hc, _, _ := exprClient(t, map[string]any{
		"output_expr": `{"labels": body.predictions.map(p, p.label), "model": headers["x-model"], "tenant": origin.headers["x-tenant"], "status": status}`,
	}, `{"predictions": [{"label": "dog"}, {"label": "cat"}]}`, "application/json")

	in := streams.Admit(jsonRequest(t, `{}`)).(streams.Event)
	out, _ := hc.call(in)
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"labels": ["dog", "cat"], "model": "v2", "tenant": "acme", "status": 200}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())
	assert.Equal(t, in.GetID(), out.GetID(), "the result continues the event")
}

// A service that answers JSON without declaring it is still read as JSON, and
// the result is then declared as what the expression produced.
func TestOutputExpr_UndeclaredJSON(t *testing.T) {
	hc, _, _ := exprClient(t, map[string]any{"output_expr": `{"n": size(body.items)}`}, `{"items": [1, 2, 3]}`, "")
	out, _ := hc.call(jsonRequest(t, `{}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"n": 3}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())
}

// A part that is the whole result of output_expr is passed on as it is, not
// serialized: the image a service returns inside JSON stays an image.
func TestOutputExpr_PartIsPassedOn(t *testing.T) {
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, image.NewGray(image.Rect(0, 0, 3, 2))))
	reply := `{"img": "` + base64.StdEncoding.EncodeToString(encoded.Bytes()) + `"}`
	hc, _, _ := exprClient(t, map[string]any{"output_expr": `image(base64.decode(body.img))`}, reply, "application/json")
	out, _ := hc.call(jsonRequest(t, `{}`))
	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	img, ok := streams.MainPart(out).(*payload.Image)
	require.True(t, ok, "expected the image itself, got %T", streams.MainPart(out))
	assert.Equal(t, "image/png", img.ContentType())
	assert.Equal(t, "image/png", out.GetContentType())
	assert.Equal(t, encoded.Bytes(), out.GetBody())
}

func TestExpr_FailuresAreUnprocessable(t *testing.T) {
	hc, received, _ := exprClient(t, map[string]any{"input_expr": `body.missing.field`}, "ok", "")
	out, serviceFailed := hc.call(jsonRequest(t, `{}`))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "input_expr")
	assert.Contains(t, string(out.GetBody()), "body.missing.field")
	assert.False(t, serviceFailed, "a failed expression is not the service's failure")
	assert.Nil(t, received.URL, "the service must not be called")

	hc, _, _ = exprClient(t, map[string]any{"output_expr": `body.missing.field`}, `{"a": 1}`, "application/json")
	out, serviceFailed = hc.call(jsonRequest(t, `{}`))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), "output_expr")
	assert.False(t, serviceFailed)
}

// Error responses of the service bypass the output expression.
func TestOutputExpr_ErrorResponsePassesThrough(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error": "bad image"}`)
	}))
	defer ts.Close()
	conf, err := parseConfiguration(map[string]any{"url": ts.URL, "output_expr": `body.predictions`})
	require.NoError(t, err)
	out, _ := NewHttpClient(*conf).call(jsonRequest(t, `{}`))
	assert.Equal(t, http.StatusBadRequest, out.GetStatus())
	assert.JSONEq(t, `{"error": "bad image"}`, string(out.GetBody()))
}

func TestExpr_Configuration(t *testing.T) {
	tests := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"invalid input", map[string]any{"input_expr": `body.`}, "invalid input_expr"},
		{"invalid output", map[string]any{"output_expr": `nope(1)`}, "invalid output_expr"},
		{"input template and expression", map[string]any{"input_expr": `body`, "input_template": `{{ . }}`}, "both input_template and input_expr"},
		{"output template and expression", map[string]any{"output_expr": `body`, "output_template": `{{ . }}`}, "both output_template and output_expr"},
		// Refused before the defaults replace what is not positive.
		{"negative instances", map[string]any{"num_instances": -3}, "valid number of instances"},
		{"negative timeout", map[string]any{"timeout": -3}, "non-negative timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.spec["url"] = "http://localhost:1"
			_, err := parseConfiguration(tt.spec)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}

	// A template on one side and an expression on the other are fine.
	_, err := parseConfiguration(map[string]any{"url": "http://localhost:1", "input_template": `{{ . }}`, "output_expr": `body`})
	require.NoError(t, err)
}
