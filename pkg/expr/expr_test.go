// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// jsonEvent returns an event with a JSON body.
func jsonEvent(t testing.TB, body string) streams.Event {
	t.Helper()
	ev, err := streams.NewGenericEvent(context.Background(), []byte(body), "http://host/path?q=1", "POST",
		map[string]string{"Content-Type": "application/json", "X-Tenant": "acme"},
		map[string]string{"q": "1"}, 200)
	require.NoError(t, err)
	return ev
}

// evalJSON evaluates source over an event with the given JSON body and
// returns the result encoded as JSON.
func evalJSON(t testing.TB, source, body string) string {
	t.Helper()
	program, err := Compile(source)
	require.NoError(t, err, "compile %s", source)
	result, err := program.Eval(context.Background(), EventVars(jsonEvent(t, body)))
	require.NoError(t, err, "evaluate %s", source)
	out, err := json.Marshal(result)
	require.NoError(t, err)
	return string(out)
}

const detections = `{
  "image": "aW1hZ2U=",
  "count": 3,
  "detections": [
    {"label": "dog", "score": 0.9, "bbox": [1, 2, 30, 40], "class_id": 16},
    {"label": "cat", "score": 0.4, "bbox": [5, 6, 70, 80], "class_id": 15},
    {"label": "dog", "score": 0.7, "bbox": [9, 9, 20, 20], "class_id": 16}
  ],
  "breeds": ["beagle", "n/a", "collie"]
}`

func TestMappings(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{"field", `body.count`, `3`},
		{"nested field", `body.detections[0].label`, `"dog"`},
		{"object", `{"n": body.count, "first": body.detections[0].label}`, `{"first":"dog","n":3}`},
		{"filter and map", `body.detections.filter(d, d.score > 0.5).map(d, d.bbox)`, `[[1,2,30,40],[9,9,20,20]]`},
		{"comparison with an integer literal", `body.detections.filter(d, d.score >= 1).size()`, `0`},
		{"double used as an index", `body.detections[body.count - 1.0].label`, `"dog"`},
		{"conditional", `body.count > 2 ? "many" : "few"`, `"many"`},
		{"optional field present", `body.?count.orValue(0)`, `3`},
		{"optional field missing", `body.?missing.orValue("none")`, `"none"`},
		{"has", `has(body.missing)`, `false`},
		{"exists", `body.detections.exists(d, d.label == "cat")`, `true`},
		{"range", `lists.range(size(body.detections)).map(i, body.breeds[i])`, `["beagle","n/a","collie"]`},
		{"string functions", `body.detections[0].label.upperAscii() + "-" + string(body.count)`, `"DOG-3"`},
		{"base64", `string(base64.decode(body.image))`, `"image"`},
		{"sort by", `body.detections.sortBy(d, d.score).map(d, d.score)`, `[0.4,0.7,0.9]`},
		{"bind", `cel.bind(dogs, body.detections.filter(d, d.label == "dog"), {"dogs": size(dogs)})`, `{"dogs":2}`},
		{"two-variable comprehension", `body.breeds.transformList(i, b, i > 0, b)`, `["n/a","collie"]`},
		{"headers", `headers["x-tenant"]`, `"acme"`},
		{"fields", `fields.q`, `"1"`},
		{"origin", `origin.method + " " + origin.path + " " + origin.headers["x-tenant"]`, `"POST /path acme"`},
		{"status and content type", `string(status) + " " + content_type`, `"200 application/json"`},
		{"bytes inside a result", `{"data": bytes("hi")}`, `{"data":"aGk="}`},
		{"non-string keys", `{1: "a", true: "b"}`, `{"1":"a","true":"b"}`},
		{"null", `null`, `null`},
		{"absent optional", `body.?missing`, `null`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.JSONEq(t, tt.want, evalJSON(t, tt.source, detections))
		})
	}
}

func TestFunctions(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{"merge", `merge(body.detections[1], {"label": "kitten", "extra": true})`,
			`{"label":"kitten","score":0.4,"bbox":[5,6,70,80],"class_id":15,"extra":true}`},
		{"merge keeps the arguments", `[merge(body.detections[1], {"label": "x"}).label, body.detections[1].label]`, `["x","cat"]`},
		{"merge in a map", `body.detections.map(d, merge(d, {"label": d.label + "!"})).map(d, d.label)`, `["dog!","cat!","dog!"]`},
		{"with a top-level key", `with(body, "count", 0).count`, `0`},
		{"with a nested path", `with(body, "detections.1.label", "kitten").detections.map(d, d.label)`, `["dog","kitten","dog"]`},
		{"with keeps the rest", `with(body, "detections.1.label", "kitten").detections[1].score`, `0.4`},
		{"with keeps the argument", `[with(body, "count", 0).count, body.count]`, `[0,3]`},
		{"with creates missing levels", `with({"a": 1}, "b.c.d", 2)`, `{"a":1,"b":{"c":{"d":2}}}`},
		{"without", `without(body.detections[0], ["bbox", "class_id", "nope"])`, `{"label":"dog","score":0.9}`},
		{"group by a string", `group_by(body.detections, "label").dog.map(d, d.score)`, `[0.9,0.7]`},
		{"group by a number", `group_by(body.detections, "class_id")[16].size()`, `2`},
		{"group by keys in a result", `group_by(body.detections, "class_id").transformMap(k, v, size(v))`, `{"15":1,"16":2}`},
		{"sum of doubles", `sum(body.detections.map(d, d.score))`, `2`},
		{"sum of integers", `sum([1, 2, 3]) + 1`, `7`},
		{"sum of nothing", `sum([])`, `0`},
		{"sum of large integers is exact", `sum([9007199254740993, 1]) == 9007199254740994`, `true`},
		{"sum of large integers", `sum([9007199254740993, 2])`, `9007199254740995`},
		{"avg", `avg([1, 2, 6])`, `3`},
		{"zip", `zip(body.detections, body.breeds).map(p, p[0].label + ":" + p[1])`, `["dog:beagle","cat:n/a","dog:collie"]`},
		{"label replacement", `lists.range(size(body.detections)).map(i,
			body.detections[i].label == "dog"
				? merge(body.detections[i], {"label": body.breeds[i]})
				: body.detections[i]).map(d, d.label)`, `["beagle","cat","collie"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.JSONEq(t, tt.want, evalJSON(t, tt.source, detections))
		})
	}
}

func TestFunctionErrors(t *testing.T) {
	tests := []struct {
		name   string
		source string
		want   string
	}{
		{"merge of a list", `merge(body.detections, {})`, "merge"},
		{"with on a scalar", `with(body, "count.x", 1)`, "has no fields"},
		{"with a list index out of range", `with(body, "detections.7.label", "x")`, "outside the list"},
		{"with a name for a list element", `with(body, "detections.first", "x")`, "index of a list element"},
		{"with an empty path", `with(body, "", 1)`, "path is empty"},
		{"group by a missing field", `group_by(body.detections, "nope")`, `has no "nope"`},
		{"group by a list", `group_by(body.detections, "bbox")`, "cannot be a map key"},
		{"sum of strings", `sum(body.breeds)`, "is not a number"},
		{"sum that overflows", `sum([9223372036854775807, 1])`, "the integer total overflows"},
		{"avg of nothing", `avg([])`, "the list is empty"},
		{"zip of different lengths", `zip(body.detections, [1])`, "different lengths"},
		{"missing field", `body.missing.x`, "no such key"},
		{"integer arithmetic on a JSON number", `body.count + 1`, "no such overload"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, err := Compile(tt.source)
			require.NoError(t, err)
			_, _, err = program.EvalBody(context.Background(), EventVars(jsonEvent(t, detections)))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			var evalErr *Error
			require.ErrorAs(t, err, &evalErr)
			assert.Equal(t, tt.source, evalErr.Source)
			assert.Equal(t, http.StatusUnprocessableEntity, Status(err))
		})
	}
}

func TestCompileErrors(t *testing.T) {
	tests := []struct {
		name    string
		compile func(string) (*Program, error)
		source  string
		want    string
	}{
		{"empty", Compile, "  ", "empty"},
		{"syntax", Compile, `body.`, "invalid expression"},
		{"unknown function", Compile, `nope(body)`, "undeclared reference"},
		{"unknown variable", Compile, `payload.x`, "undeclared reference"},
		{"wrong argument type", Compile, `with(body, 1, 2)`, "no matching overload"},
		{"results outside a merge", Compile, `results[0]`, "undeclared reference"},
		{"body in a merge", CompileMerge, `body.x`, "undeclared reference"},
		{"condition that is not boolean", CompileCondition, `"yes"`, "must produce a boolean"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.compile(tt.source)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestConditions(t *testing.T) {
	ev := jsonEvent(t, `{"kind": "cat", "score": 0.8, "flag": true, "name": "x"}`)
	tests := []struct {
		source string
		want   bool
	}{
		{`body.kind == "cat"`, true},
		{`body.kind == "dog" || body.score > 0.5`, true},
		{`body.kind in ["dog", "bird"]`, false},
		{`has(body.missing)`, false},
		{`body.flag`, true},
		{`headers["x-tenant"] == "acme" && fields.q == "1"`, true},
	}
	for _, tt := range tests {
		t.Run(tt.source, func(t *testing.T) {
			program, err := CompileCondition(tt.source)
			require.NoError(t, err)
			got, err := program.EvalBool(context.Background(), EventVars(ev))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	// A dynamically typed condition is checked when it is evaluated.
	program, err := CompileCondition(`body.name`)
	require.NoError(t, err)
	_, err = program.EvalBool(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "must produce a boolean")
}

func TestBodyResults(t *testing.T) {
	ev := jsonEvent(t, `{"text": "hello", "data": "aGk="}`)
	tests := []struct {
		name        string
		source      string
		body        string
		contentType string
	}{
		{"string", `body.text + "!"`, "hello!", ContentTypeText},
		{"bytes", `base64.decode(body.data)`, "hi", ""},
		{"map", `{"a": 1}`, `{"a":1}`, ContentTypeJSON},
		{"list", `[1, 2]`, `[1,2]`, ContentTypeJSON},
		{"number", `1.5`, `1.5`, ContentTypeJSON},
		{"boolean", `true`, `true`, ContentTypeJSON},
		{"whole double", `2.0 * 2.0`, `4`, ContentTypeJSON},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			program, err := Compile(tt.source)
			require.NoError(t, err)
			body, contentType, err := program.EvalBody(context.Background(), EventVars(ev))
			require.NoError(t, err)
			assert.Equal(t, tt.body, string(body))
			assert.Equal(t, tt.contentType, contentType)
		})
	}
}

func TestEvalNativeAndString(t *testing.T) {
	ev := jsonEvent(t, `{"n": 2, "items": [1, "a", null]}`)

	program, err := Compile(`{"n": body.n, "items": body.items, "size": size(body.items)}`)
	require.NoError(t, err)
	got, err := program.Eval(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"n": 2.0, "items": []any{1.0, "a", nil}, "size": int64(3)}, got)

	for source, want := range map[string]string{
		`"a" + "b"`:      "ab",
		`body.n`:         "2",
		`size(body)`:     "2",
		`true`:           "true",
		`1.5`:            "1.5",
		`headers.?nope`:  "",
		`fields.?q`:      "1",
		`bytes("raw")`:   "raw",
		`origin.method`:  "POST",
		`string(status)`: "200",
	} {
		program, err := Compile(source)
		require.NoError(t, err, source)
		text, err := program.EvalString(context.Background(), EventVars(ev))
		if source == `headers.?nope` {
			require.Error(t, err, "an absent optional has no text")
			continue
		}
		require.NoError(t, err, source)
		assert.Equal(t, want, text, source)
	}

	program, err = Compile(`body.items`)
	require.NoError(t, err)
	_, err = program.EvalString(context.Background(), EventVars(ev))
	require.Error(t, err)
}

func TestDecodeBody(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		contentType string
		want        any
	}{
		{"empty", "", "application/json", nil},
		{"json", `{"a": 1}`, "application/json; charset=utf-8", map[string]any{"a": 1.0}},
		{"json suffix", `[1]`, "application/problem+json", []any{1.0}},
		{"json scalar", `"x"`, "application/json", "x"},
		{"text", `{"a": 1}`, "text/csv", `{"a": 1}`},
		{"plain text", `hello`, "text/plain; charset=utf-8", "hello"},
		{"json sent as plain text", `{"a": 1}`, "text/plain; charset=utf-8", map[string]any{"a": 1.0}},
		{"image", "\xff\xd8", "image/jpeg", []byte("\xff\xd8")},
		{"octet stream", `{"a": 1}`, "application/octet-stream", []byte(`{"a": 1}`)},
		{"undeclared json object", ` {"a": 1}`, "", map[string]any{"a": 1.0}},
		{"undeclared json array", `[true]`, "application/x-www-form-urlencoded", []any{true}},
		{"undeclared text", `hello`, "", "hello"},
		{"undeclared number stays text", `42`, "", "42"},
		{"undeclared broken json is text", `{"a": `, "", `{"a": `},
		{"undeclared binary", "\xff\xfe\x00", "", []byte("\xff\xfe\x00")},
		{"numbers are doubles", `{"i": 7, "f": 1.5, "e": 1e3, "neg": -2, "big": 12345678901234567890, "nested": [[1], {"n": 2}]}`, "application/json",
			map[string]any{"i": 7.0, "f": 1.5, "e": 1000.0, "neg": -2.0, "big": 12345678901234567890.0, "nested": []any{[]any{1.0}, map[string]any{"n": 2.0}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeBody([]byte(tt.body), tt.contentType)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	for _, invalid := range []string{`{"a": `, `{"a": 1} trailing`, `[1,]`, `{a: 1}`, `{"a": NaN}`} {
		_, err := DecodeBody([]byte(invalid), "application/json")
		require.Error(t, err, invalid)
		assert.Contains(t, err.Error(), "not valid JSON")
	}
}

func TestBodyIsDecodedOnlyWhenUsed(t *testing.T) {
	// The body is declared as JSON but is not: an expression that does not
	// use it must not fail.
	ev := jsonEvent(t, `not json`)

	program, err := Compile(`headers["x-tenant"]`)
	require.NoError(t, err)
	text, err := program.EvalString(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, "acme", text)

	program, err = Compile(`body.x`)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not valid JSON")
}

func TestBinaryAndTextBodies(t *testing.T) {
	image, err := streams.NewGenericEvent(context.Background(), []byte{0xff, 0xd8, 0xff}, "", "",
		map[string]string{"Content-Type": "image/jpeg"}, nil, 200)
	require.NoError(t, err)
	// An image body is an image: its bytes are bytes(body), and in a JSON
	// result it is a base64 string.
	program, err := Compile(`{"image_b64": body, "again": base64.encode(bytes(body)), "size": size(bytes(body))}`)
	require.NoError(t, err)
	body, _, err := program.EvalBody(context.Background(), EventVars(image))
	require.NoError(t, err)
	assert.JSONEq(t, `{"image_b64": "/9j/", "again": "/9j/", "size": 3}`, string(body))

	// It passes through an expression unchanged, with its content type.
	program, err = Compile(`body`)
	require.NoError(t, err)
	body, contentType, err := program.EvalBody(context.Background(), EventVars(image))
	require.NoError(t, err)
	assert.Equal(t, []byte{0xff, 0xd8, 0xff}, body)
	assert.Equal(t, "image/jpeg", contentType)

	// Bytes of no particular type pass through too; they do not say what
	// they are.
	binary, err := streams.NewGenericEvent(context.Background(), []byte{0xff, 0xfe, 0x00}, "", "",
		map[string]string{"Content-Type": "application/octet-stream"}, nil, 200)
	require.NoError(t, err)
	body, contentType, err = program.EvalBody(context.Background(), EventVars(binary))
	require.NoError(t, err)
	assert.Equal(t, []byte{0xff, 0xfe, 0x00}, body)
	assert.Empty(t, contentType)
	program, err = Compile(`{"data": base64.encode(body), "size": size(body)}`)
	require.NoError(t, err)
	body, _, err = program.EvalBody(context.Background(), EventVars(binary))
	require.NoError(t, err)
	assert.JSONEq(t, `{"data": "//4A", "size": 3}`, string(body))

	text, err := streams.NewGenericEvent(context.Background(), []byte("hello world"), "", "",
		map[string]string{"Content-Type": "text/plain"}, nil, 200)
	require.NoError(t, err)
	program, err = Compile(`{"words": body.split(" ")}`)
	require.NoError(t, err)
	body, _, err = program.EvalBody(context.Background(), EventVars(text))
	require.NoError(t, err)
	assert.JSONEq(t, `{"words": ["hello", "world"]}`, string(body))
}

func TestOriginOfAnEventFromASource(t *testing.T) {
	admitted := streams.Admit(jsonEvent(t, `{}`)).(streams.Event)
	derived, err := streams.Derive(admitted).WithBody([]byte(`{"x": 1}`)).
		WithHeaders(map[string]string{"Content-Type": "application/json", "X-Reply": "yes"}).Build()
	require.NoError(t, err)

	program, err := Compile(`[origin.headers["x-tenant"], origin.fields.q, origin.id == id, "x-tenant" in headers, headers["x-reply"]]`)
	require.NoError(t, err)
	got, err := program.Eval(context.Background(), EventVars(derived))
	require.NoError(t, err)
	assert.Equal(t, []any{"acme", "1", true, false, "yes"}, got)
}

func TestMerge(t *testing.T) {
	first := jsonEvent(t, `{"label": "dog", "score": 0.9}`)
	second := jsonEvent(t, `{"label": "cat", "score": 0.6}`)

	program, err := CompileMerge(`{
		"labels": results.map(r, r.label),
		"best": results.sortBy(r, r.score)[size(results) - 1].label,
		"mean": avg(results.map(r, r.score)),
		"method": origin.method
	}`)
	require.NoError(t, err)
	body, contentType, err := program.EvalBody(context.Background(), MergeVars([]any{first, second}))
	require.NoError(t, err)
	assert.Equal(t, ContentTypeJSON, contentType)
	assert.JSONEq(t, `{"labels": ["dog", "cat"], "best": "dog", "mean": 0.75, "method": "POST"}`, string(body))

	// A branch that did not contribute is null.
	program, err = CompileMerge(`results.filter(r, r != null).map(r, r.label)`)
	require.NoError(t, err)
	body, _, err = program.EvalBody(context.Background(), MergeVars([]any{nil, second}))
	require.NoError(t, err)
	assert.JSONEq(t, `["cat"]`, string(body))

	// A result that cannot be decoded fails the merge.
	broken := jsonEvent(t, `{"label": `)
	_, _, err = program.EvalBody(context.Background(), MergeVars([]any{first, broken}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "result 1")
}

func TestCostLimit(t *testing.T) {
	t.Cleanup(func() { SetCostLimit(0) })
	source := `lists.range(1000).map(i, lists.range(1000).map(j, i * j)).size()`

	SetCostLimit(10_000)
	program, err := Compile(source)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, `{}`)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cost limit of 10000 was exceeded")
	assert.Equal(t, http.StatusUnprocessableEntity, Status(err))

	// The limit also bounds the functions added by this package.
	program, err = Compile(`sum(lists.range(1000).map(i, sum(body.numbers)))`)
	require.NoError(t, err)
	numbers, _ := json.Marshal(map[string]any{"numbers": make([]int, 5000)})
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, string(numbers))))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cost limit")

	// A program keeps the limit it was compiled with.
	SetCostLimit(0)
	assert.Equal(t, DefaultCostLimit, CostLimit())
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, string(numbers))))
	require.Error(t, err)

	program, err = Compile(`lists.range(100).map(i, i * 2).size()`)
	require.NoError(t, err)
	got, err := program.Eval(context.Background(), EventVars(jsonEvent(t, `{}`)))
	require.NoError(t, err)
	assert.Equal(t, int64(100), got)
}

// with(obj, path, value) copies every container along the path: each copy is
// charged, so that rewriting a field deep in a large map many times is
// stopped like the same work done with merge.
func TestCostLimitBoundsWith(t *testing.T) {
	inner := make(map[string]int, 20_000)
	for i := 0; i < 20_000; i++ {
		inner[fmt.Sprintf("k%d", i)] = i
	}
	body, err := json.Marshal(map[string]any{"a": inner})
	require.NoError(t, err)
	ev := jsonEvent(t, string(body))

	program, err := Compile(`lists.range(300).map(i, with(body, "a.x", i)).size()`)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cost limit of 1000000 was exceeded")

	// One such call is well within the limit.
	program, err = Compile(`with(body, "a.x", 1).a.size()`)
	require.NoError(t, err)
	got, err := program.Eval(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Equal(t, int64(20_001), got)
}

// CEL shares values by reference while it evaluates: a list of a thousand
// references to the body is cheap to build, but its conversion to the
// result copies the body a thousand times. The conversion counts against the
// cost limit.
func TestCostLimitBoundsTheSizeOfTheResult(t *testing.T) {
	items := make([]map[string]any, 2000)
	for i := range items {
		items[i] = map[string]any{"name": strings.Repeat("x", 40), "n": i}
	}
	body, err := json.Marshal(map[string]any{"items": items})
	require.NoError(t, err)
	require.Greater(t, len(body), 100_000)
	ev := jsonEvent(t, string(body))

	program, err := Compile(`lists.range(1000).map(i, body)`)
	require.NoError(t, err)
	_, _, err = program.EvalBody(context.Background(), EventVars(ev))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cost limit of 1000000 was exceeded: the result is too large")
	assert.Equal(t, http.StatusUnprocessableEntity, Status(err))
	_, err = program.Eval(context.Background(), EventVars(ev))
	require.Error(t, err)

	// Long strings count by their length.
	program, err = Compile(`lists.range(1000).map(i, body.text)`)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, `{"text": "`+strings.Repeat("y", 200_000)+`"}`)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the result is too large")

	// The body itself, and a few copies of it, are fine.
	program, err = Compile(`[body, body, body]`)
	require.NoError(t, err)
	out, _, err := program.EvalBody(context.Background(), EventVars(ev))
	require.NoError(t, err)
	assert.Greater(t, len(out), 3*len(body)-10)
}

// The JSON and YAML functions of the encoders extension work under the cost
// limit (cel-go declares them unbounded), and are charged by the length of
// the text.
func TestJSONAndYAMLFunctions(t *testing.T) {
	ev := jsonEvent(t, `{"doc": "{\"a\": [1, 2]}", "yaml": "a: [1, 2]"}`)
	for source, want := range map[string]any{
		`json.parse(body.doc).value().a.size()`:      int64(2),
		`json.parse(body.doc).hasValue()`:            true,
		`json.encode({"b": 1})`:                      `{"b":1}`,
		`yaml.parse(body.yaml).value().a.size()`:     int64(2),
		`json.parse(json.encode(body)).value().yaml`: "a: [1, 2]",
	} {
		program, err := Compile(source)
		require.NoError(t, err, source)
		got, err := program.Eval(context.Background(), EventVars(ev))
		require.NoError(t, err, source)
		assert.Equal(t, want, got, source)
	}

	// Parsing a large document many times is stopped.
	big := `{"doc": "` + strings.Repeat(" ", 200_000) + `{}"}`
	program, err := Compile(`lists.range(100).map(i, json.parse(body.doc)).size()`)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, big)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the cost limit of 1000000 was exceeded")
}

func TestContextStopsEvaluation(t *testing.T) {
	t.Cleanup(func() { SetCostLimit(0) })
	SetCostLimit(1 << 40)
	program, err := Compile(`lists.range(100000).map(i, lists.range(1000).map(j, i * j).size()).size()`)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = program.Eval(ctx, EventVars(jsonEvent(t, `{}`)))
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
	assert.Equal(t, http.StatusGatewayTimeout, Status(err))
	assert.Less(t, time.Since(started), 5*time.Second)

	// A cancelled context (the caller went away) is not the event's fault:
	// 499, not 422.
	cancelled, stop := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, stop)
	_, err = program.Eval(cancelled, EventVars(jsonEvent(t, `{}`)))
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.Canceled), "got %v", err)
	assert.Equal(t, StatusClientClosedRequest, Status(err))
	assert.Equal(t, 499, Status(err))
}

func TestConcurrentEvaluation(t *testing.T) {
	program, err := Compile(`body.detections.filter(d, d.score > 0.5).map(d, merge(d, {"seen": true})).size()`)
	require.NoError(t, err)
	ev := jsonEvent(t, detections)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				got, err := program.Eval(context.Background(), EventVars(ev))
				if err != nil || got != int64(2) {
					t.Errorf("got %v, %v", got, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestErrorMessageAbbreviatesTheExpression(t *testing.T) {
	source := `body.missing.x + "` + strings.Repeat("a", 300) + `"`
	program, err := Compile(source)
	require.NoError(t, err)
	_, err = program.Eval(context.Background(), EventVars(jsonEvent(t, `{}`)))
	require.Error(t, err)
	assert.Less(t, len(err.Error()), 250)
	assert.Contains(t, err.Error(), "...")
}
