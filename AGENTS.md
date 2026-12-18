<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Instructions for coding agents

Service Graph is a Go binary that runs a YAML graph: a source, a flow of nodes, sinks. The [README](README.md) is the reference for people, and is published as the documentation site (`make docs-build`). The [`skills/`](skills/) folder holds the two skills users install to have an agent write graphs (`npx skills add scc-digitalhub/digitalhub-servicegraph`); it holds nothing but skill folders.

Checks before you hand over a change: `gofmt -l .` prints nothing, `go vet ./...` is clean, `HEALTH_PORT=0 go test ./...` passes, and `make docs-build` succeeds when the README changed.

## Keep the catalog of the skill in step with the code

[`skills/build-service-graph/assets/catalog.json`](skills/build-service-graph/assets/catalog.json) describes what a graph may contain, for the agents that write graphs: the keys of a graph file, every kind of source, sink and node with every setting, the operations of the `media` and `openai` nodes, the node types, and the variables and functions of expressions. It is written by hand from the code. It is not generated, and nothing in the binary reads it.

**Update it in the same change** whenever you change what a graph can say:

| You change | Update in the catalog |
|---|---|
| A `Configuration` type, or the parsing and validation of a source (`pkg/sources/*`), a sink (`pkg/sinks/*`) or a node (`pkg/nodes/*`): a setting added, removed or renamed; a default; what is required; the values accepted; what cannot be combined | The entry of that kind under `sources`, `sinks` or `nodes` |
| A kind registered or removed | Add or remove the kind |
| A media operation (`pkg/nodes/media`: `register(...)`, the parameters it decodes, what it accepts or produces, whether it drops events) | `nodes.media.operations` |
| The table of operations of the `openai` node (`operations` in `pkg/nodes/openaiclient/config.go`) | `nodes.openai.operations` |
| `EnsembleSpec` or `ForEachSpec` (`pkg/streams/flow`), or the rules of composite nodes (`pkg/app/app.go`) | `node_types` |
| The types of a graph file, a node, a queue or an entry of `outputs` (`pkg/model`) | `graph` |
| A function added to expressions, or a variable (`pkg/expr`) | `expressions` |

Then set `updated` to the date of the change. A change that touches none of these needs no update.

Two things are generated from the catalog, and follow it with no work of yours beyond one command:

- **The designer** (`web/`) takes its lists from it (`web/src/catalog.js`): the kinds, the settings of each, the values a setting accepts, the operations. Its other checks, in the `validate*` functions of `web/src/validate.js`, are rules written by hand: when a change alters such a rule (a range, what is required), change the function too. `npm test` in `web/` runs its tests.
- **The JSON Schema of a graph file**, for editors (`docs/site/schema/graph.schema.json`, published on the documentation site). Regenerate it with `node scripts/graph-schema.mjs` after every change to the catalog; a test of the designer fails while it is not what the catalog gives, and another checks it against every graph of the repository.

The README section of the kind describes settings too: keep it in agreement with the code.

Tests fail when the two drift apart: `TestSkills_CatalogDescribesTheCode` (in [`skill_test.go`](skill_test.go): the kinds against the registries, and every setting against the JSON tags of its type, nested keys included), and `TestSkillCatalog*` in `pkg/nodes/media`, `pkg/nodes/openaiclient` and `pkg/expr` (the operations, the functions). They check names and structure, not what the descriptions say: a changed default or a new rule passes them. Read the code, not only the test output.

### How an entry is written

Every statement comes from the code: the configuration struct and its comments, and the function that parses and validates the spec (that is where a setting is required, has a default, accepts a closed set of values, or excludes another). The README is for the wording. Where the README and the code disagree, the catalog follows the code; say so when you hand over, so that the README can be corrected.

A kind:

```json
"rtsp": {
  "doc": "One sentence: what the kind is for, and what an event carries (a source) or what it does with a result (a sink, a node).",
  "fields": [ ... ],
  "requires_output": true,
  "calls_service": true,
  "notes": ["Rules that are not one setting, as the code enforces them."],
  "operations": [ ... ]
}
```

`requires_output` is for a source with no request/reply mode; `calls_service` for a node that calls a service outside the graph; `operations` only for `media` and `openai`. A kind that reads no settings has `"fields": []`.

A setting:

```json
{
  "name": "input_expr",
  "type": "string",
  "required": true,
  "default": "30",
  "role": "expression",
  "result": "body",
  "values": ["grpc", "rest"],
  "excludes": ["input_template"],
  "doc": "One or two sentences: what it does, with its unit.",
  "fields": [ ... ]
}
```

- `name`: the JSON tag. One entry per exported member with a JSON tag, and nothing else.
- `type`: in the words of a graph file: `string`, `int`, `number`, `bool`, `list of string`, `map of string`, `object`, `list of object`, `any`. Where the Go type says nothing (`any`, `[]any`), say what the value is (`list of operation`, `box or expression`).
- `required`: only when validation refuses the graph without it.
- `default`: the value used when the setting is left out, written as in YAML (`"30"`, `"POST"`, `"[500, 502, 503, 504]"`). Leave it out when there is none or when it is derived from other settings (say how in `doc`). Never guess one.
- `role`: `address` (something outside the graph), `secret` (a credential), `expression` (CEL; then `result`: `body` when the value becomes the content of the event or of the request, or `bool`, `list`, `string`, `number`), `template` (a Go template). Left out for plain data.
- `values`: only for a closed set the code enforces; with `ignore_case: true` when the code reads the value in either case (it lowercases or uppercases it). `excludes`: only when validation refuses the two together.
- `aliases`: older names of the setting that the code still reads (`retry_backoff` for `retry_backoff_ms` of the RTSP source). The designer and the schema accept them.
- `fields`: the keys of an object, or of the elements of a list of objects, written the same way.
- `doc`: plain sentences for someone writing a graph, with units (seconds, milliseconds, bytes). Say what happens when a setting is left out if that matters for safety (for `forward_headers`: every header of the caller is forwarded). No Markdown.

A media operation has `name`, `doc`, `accepts` (the kinds of value it takes, as the node names them without the article: `bytes`, `image`, `list of images`, `audio`, `tensor`, `WAV bytes`), `produces`, `drops` when it may emit nothing, and `params` written as settings. An operation of the `openai` node has `name`, `doc`, `path`, `encoding` (`json` or `multipart`), `requires`, `streams`, `outputs` (the values of the node's `output` setting it accepts) and `messages` (the field of the request the messages go in, for an operation that takes them), as its table and its validation have them.

Keep the file as it is laid out: indented by two spaces, the kinds of each section in alphabetical order, the settings of a kind in the order of its configuration type. The skill tells agents to read one kind at a time (`jq '.nodes.http' assets/catalog.json`).
