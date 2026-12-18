# Expressions

Read this when writing a mapping, a condition or a merge. Expressions are written in [CEL](https://cel.dev). Every one is compiled when the graph is checked (`servicegraph --validate`): a syntax error, an unknown function or variable stops there. Field names inside `body` cannot be checked: they are only known when an event arrives, and a wrong one fails that event with status 422. Take them from the service descriptor and its example answers, never from memory. Full reference: <https://scc-digitalhub.github.io/digitalhub-servicegraph/reference/expressions/>.

## Contents

- [Where expressions go](#where-expressions-go)
- [Variables](#variables)
- [What an expression produces](#what-an-expression-produces)
- [Two traps](#two-traps)
- [Functions](#functions)
- [Pictures, audio and tensors](#pictures-audio-and-tensors)

## Where expressions go

| Place | Key | Gives |
|---|---|---|
| Switch branch | `when` | A boolean |
| `http` and `websocket` nodes | `input_expr`, `output_expr` | The request body; the result, from the response |
| `openinference` node | `input_exprs` (a list of `name` and `expr`), `output_expr` | The data of an input tensor; the result |
| `openai` node | `expr` entries in `messages`, `param_exprs`, `input_expr`, `output_expr` | Message content; a field of the request; the whole request; the result |
| `ensemble` | `expr` with `merge_mode: expr` | The merged body |
| `foreach` | `items` | The list to go over |
| `transform` node | `expr`, `headers`, `parts` | The body; a header value; a named part |
| `media` node | `input`; `box`, `boxes`, `regions`, `labels` of its operations (when written as a string) | The value to work on; the parameter |

In YAML, write a one-line expression in single quotes (`when: 'body.count > 0'`), and a longer one as a block (`output_expr: |`). CEL strings use double quotes.

## Variables

| Variable | Content |
|---|---|
| `body` | The content of the event: decoded JSON, a string, a picture, audio, a tensor, bytes |
| `parts` | The named parts, by name: `parts.image` |
| `headers` | The headers, names in **lower case**: `headers["content-type"]` |
| `fields` | The query parameters |
| `status`, `content_type`, `id` | The status, content type and ID of the event |
| `origin` | The request the source received: `origin.headers`, `origin.fields`, `origin.method`, `origin.path`, `origin.id` |
| `results` | In an ensemble merge only, in place of `body` and the others: the bodies of the branches, in branch order (`null` for a failed branch with `on_error: partial`) |

In `output_expr`, `body`, `headers` and `status` are those of the service's response; `parts` and `origin` are still those of the event. The answer of a service replaces `body`: what was there before the call is gone unless it was kept in `parts`.

`body` follows the content type: JSON is decoded (`application/json`, and a JSON object or array sent as text); `image/...` is a picture; the audio of an RTSP source is an audio buffer; an upload with an `audio/...` type, or `application/octet-stream`, is bytes; other text is a string; an empty body is `null`, and so is a part made from one (the text of a transcription with nothing in it): test for `null` before calling a string function on what may be empty.

## What an expression produces

Where an expression gives the content of an event or the body of a request:

| Result | Becomes |
|---|---|
| A map, a list, a number, a boolean | JSON (`application/json`) |
| A string | Text (`text/plain`) |
| A picture, audio, a tensor, alone | Itself: a picture stays a picture (`expr: 'parts.image'`) |
| A picture or audio inside a map or a list | A base64 string; a list of pictures (the crops of a `media` node) a list of them |
| A tensor inside a map or a list | Its JSON object (name, datatype, shape, data) |

## Two traps

**JSON numbers are doubles.** Comparing with an integer works (`body.count > 1`). Arithmetic does not mix: `body.count + 1` is an error. Write `body.count + 1.0`, or `int(body.count) + 1`. An index must be an integer: `list[int(body.i)]`.

**A missing field is an error, not an empty value.** Test with `has(body.field)`, or give a default: `body.?field.orValue(0)`. In a `when`, write `has(body.kind) && body.kind == "cat"` when the field may be absent.

## Functions

Standard CEL: `size`, `has`, `in`, `.filter(x, ...)`, `.map(x, ...)`, `.exists(x, ...)`, `.all(x, ...)`, `matches` (regular expressions), `int`, `double`, `string`, the ternary `a ? b : c`.

String methods: `startsWith`, `endsWith`, `contains`, `matches`. Extensions: strings (`trim`, `split`, `join`, `replace`, `substring`, `indexOf`, `lowerAscii`, `upperAscii`, `format`), `base64.encode`, `base64.decode`, `json.parse(text).orValue({})`, `json.encode`, math (`math.greatest`, `math.least`, `math.round`), lists (`lists.range(n)`, `sort`, `sortBy`, `distinct`, `flatten`, `slice`), `cel.bind(name, value, expr)` to name a value, two-variable comprehensions (`list.transformList(i, x, ...)`), optional values (`body.?a.?b.orValue(default)`).

Service Graph adds `merge`, `with`, `without`, `group_by`, `sum`, `avg`, `zip`, `cosine`, `data_url`, `wav`, `pixels`, `image`, `audio`, and `bytes` and `string` of a picture, audio or a tensor. `assets/catalog.json` has each with its signature and what it returns (`jq '.expressions.functions' assets/catalog.json`): read it before using one. The two that every graph needs: `merge(a, b)` is map `a` with the entries of `b` (`b` wins), and `without(obj, ["key"])` is `obj` without those keys.

The index of the highest of a list of numbers (the class of the best score): `lists.range(size(d)).sortBy(i, -d[i])[0]`; the highest itself: `math.greatest(d)`.

There is no assignment and no loop with state. To change one field of every element, map and merge:

```yaml
- type: "service"
  name: "relabel"
  config:
    kind: "transform"
    spec:
      expr: |
        {
          "detections": body.detections
            .filter(d, d.score > 0.5)
            .map(d, merge(d, {"label": d.label.lowerAscii()})),
          "count": size(body.detections)
        }
      headers:
        X-Detections: 'size(body.detections)'
```

An expression has a cost limit (about one unit per operation and per element visited or copied; 1,000,000 by default). Comparing every element of a list with every other is quadratic: a few hundred elements can reach it. Raise it for the whole graph with `expressions: {cost_limit: 5000000}` at the top level, only when a case shows it is needed.

## Pictures, audio and tensors

An expression does not look inside these. It reads their properties, converts them, or passes them on.

A picture has `width`, `height` and `content_type`; an audio buffer `sample_rate`, `bit_depth`, `channels`, `frames` and `duration` (seconds); a tensor `name`, `datatype`, `shape` and `elements`. `pixels(img)` gives the pixels as a `UINT8` tensor `[height, width, 3]`; `bytes(value)` the encoded picture, the PCM samples or the raw elements; `data_url(img)` and `wav(audio)` what their names say (the catalog has the signatures).

`image(bytes)` reads a JPEG or PNG that arrives inside JSON: `image(base64.decode(body.image_b64))`. `audio(bytes)` reads a WAV file.

The output tensors of an `openinference` node are named parts (`parts.output0.shape`), and the body is the JSON document of the answer, where the data of a tensor is a flat list: `body.outputs[0].data`, or by name, `body.outputs.filter(o, o.name == "output0")[0].data`. Element `[i, j]` of a tensor of shape `[1, N, M]` is `data[i * M + j]`.
