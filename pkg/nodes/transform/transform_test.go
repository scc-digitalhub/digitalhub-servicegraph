// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package transform

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newNode(t *testing.T, spec map[string]any) *transformer {
	t.Helper()
	conf, err := parseConfiguration(spec)
	require.NoError(t, err)
	return newTransformer(conf, "reshape", nil)
}

func request(t *testing.T, body, contentType string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), []byte(body), "http://graph/in?top_k=3", "POST",
		map[string]string{"Content-Type": contentType, "X-Tenant": "acme"}, map[string]string{"top_k": "3"}, 200)
	require.NoError(t, err)
	return streams.Admit(ev).(streams.Event)
}

func TestTransform_Body(t *testing.T) {
	node := newNode(t, map[string]any{
		"expr": `{"labels": body.detections.filter(d, d.score > 0.5).map(d, d.label), "tenant": headers["x-tenant"]}`,
	})
	in := request(t, `{"detections": [{"label": "dog", "score": 0.9}, {"label": "cat", "score": 0.2}]}`, "application/json")
	out := node.process(in)

	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.JSONEq(t, `{"labels": ["dog"], "tenant": "acme"}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())
	assert.Equal(t, in.GetID(), out.GetID(), "the result continues the event")
	assert.Equal(t, "acme", out.GetHeader("X-Tenant"), "the other headers are kept")
	assert.Equal(t, "3", out.GetField("top_k"))
	assert.Equal(t, "POST", out.GetMethod())
	assert.JSONEq(t, `{"detections": [{"label": "dog", "score": 0.9}, {"label": "cat", "score": 0.2}]}`, string(in.GetBody()),
		"the incoming event is not modified")
}

// The content type follows the result: JSON for structured values, text for
// strings; bytes keep the content type of the event.
func TestTransform_ContentType(t *testing.T) {
	out := newNode(t, map[string]any{"expr": `body.text.upperAscii()`}).process(request(t, `{"text": "hi"}`, "application/json"))
	assert.Equal(t, "HI", string(out.GetBody()))
	assert.Equal(t, "text/plain", out.GetContentType())

	out = newNode(t, map[string]any{"expr": `base64.decode(body.image_b64)`, "headers": map[string]any{"Content-Type": `"image/jpeg"`}}).
		process(request(t, `{"image_b64": "/9j/"}`, "application/json"))
	assert.Equal(t, []byte{0xff, 0xd8, 0xff}, out.GetBody())
	assert.Equal(t, "image/jpeg", out.GetContentType())

	out = newNode(t, map[string]any{"expr": `{"image_b64": body}`}).process(request(t, "\xff\xd8\xff", "image/jpeg"))
	assert.JSONEq(t, `{"image_b64": "/9j/"}`, string(out.GetBody()))
	assert.Equal(t, "application/json", out.GetContentType())
}

// Headers alone can be set: the body is then passed on untouched.
func TestTransform_Headers(t *testing.T) {
	node := newNode(t, map[string]any{"headers": map[string]any{
		"X-Count":  `size(body.items)`,
		"x-tenant": `headers["x-tenant"] + "-" + fields.top_k`,
	}})
	in := request(t, `{"items": [1, 2, 3]}`, "application/json")
	out := node.process(in)

	require.Equal(t, 200, out.GetStatus(), string(out.GetBody()))
	assert.Equal(t, in.GetBody(), out.GetBody())
	assert.Equal(t, "3", out.GetHeader("X-Count"))
	assert.Equal(t, "acme-3", out.GetHeader("X-Tenant"))
	assert.Len(t, out.GetHeaders(), 3, "a header set in another case replaces the existing one")
}

func TestTransform_FailuresAreUnprocessable(t *testing.T) {
	out := newNode(t, map[string]any{"expr": `body.missing.field`}).process(request(t, `{}`, "application/json"))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), `node \"reshape\": expr`)
	assert.Contains(t, string(out.GetBody()), "body.missing.field")

	out = newNode(t, map[string]any{"headers": map[string]any{"X-List": `body.items`}}).process(request(t, `{"items": []}`, "application/json"))
	assert.Equal(t, http.StatusUnprocessableEntity, out.GetStatus())
	assert.Contains(t, string(out.GetBody()), `header \"X-List\"`)
}

func TestTransform_Flow(t *testing.T) {
	spec := &model.NodeConfig{Kind: Kind, NodeName: "double", Spec: map[string]any{"expr": `{"n": body.n * 2.0}`}}
	factory, err := nodes.RegistrySingleton.FactoryFor(Kind, spec)
	require.NoError(t, err)
	defer factory.Close()
	f, err := factory.NewFlow(context.Background())
	require.NoError(t, err)

	failed := streams.NewErrorEvent(context.Background(), assert.AnError, 502)
	go func() {
		f.In() <- request(t, `{"n": 2}`, "application/json")
		f.In() <- failed
		f.In() <- []byte(`{"n": 5}`)
		close(f.In())
	}()
	var got []streams.Event
	timeout := time.After(3 * time.Second)
	for done := false; !done; {
		select {
		case out, ok := <-f.Out():
			if !ok {
				done = true
				break
			}
			got = append(got, out.(streams.Event))
		case <-timeout:
			t.Fatal("the flow did not finish")
		}
	}
	require.Len(t, got, 3)
	assert.JSONEq(t, `{"n": 4}`, string(got[0].GetBody()))
	assert.Same(t, failed, got[1], "error events go around the node")
	assert.JSONEq(t, `{"n": 10}`, string(got[2].GetBody()), "elements that are not events are transformed too")
}

func TestTransform_Configuration(t *testing.T) {
	tests := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"nothing to do", map[string]any{}, "requires an expr, headers or parts"},
		{"invalid part expression", map[string]any{"parts": map[string]any{"image": `body.`}}, `part "image"`},
		{"invalid expression", map[string]any{"expr": `body.`}, "invalid expr"},
		{"invalid header expression", map[string]any{"headers": map[string]any{"X-A": `nope()`}}, `header "X-A"`},
		{"negative instances", map[string]any{"expr": `body`, "num_instances": -1}, "non-negative num_instances"},
		{"unknown key", map[string]any{"expr": `body`, "expression": `body`}, "expression"},
	}
	processor := &Processor{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := processor.Validate(&model.NodeConfig{Kind: Kind, Spec: tt.spec})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
	require.NoError(t, processor.Validate(&model.NodeConfig{Kind: Kind, Spec: map[string]any{"expr": `body`, "num_instances": 4}}))
}
