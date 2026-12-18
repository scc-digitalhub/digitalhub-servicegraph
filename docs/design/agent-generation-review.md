<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Generating service graphs with a coding agent: review of the `skills` branch

- Scope: the four commits of `skills` that are not on `main` (`82a7c6a` binary distribution, `7bfb1ba` skills and dry run, `bfb06b1` catalog and evaluation, `d67e752` evaluation and schema alignment), read against `main` and against [the design](agent-generation-design.md).
- Date: 18 December 2026.

## Summary

The branch does what the design says, and the checks pass. The dry run, `--validate` with every error and `--json`, the catalog, the two skills, the model catalog, the evaluation set, the designer lists and the JSON Schema are all there. Where they were checked against the code, they agree with it.

One defect breaks a mechanism the design relies on: the command it gives to install the skills of a release does not install a release (H1). Two defects in the scorer of the evaluation let a wrong result pass a check (M1, M2), which weakens the numbers in phases 5 and 6. The other findings are smaller: gaps between the skills and the design, a release workflow that publishes before its binaries, tests that check less than the design says, and stale passages in the design itself.

| Severity | Count | Where |
|---|---|---|
| High | 1 | Distribution of the skills |
| Medium | 5 | Evaluation scorer, skills and brief format, release |
| Low | 15 | Dry run, skills, tests, schema, designer, installer, design document |

## What was run

| Check | Result |
|---|---|
| `gofmt -l .` | Nothing printed |
| `go vet ./...` | Clean |
| `HEALTH_PORT=0 go test ./...` | 37 packages pass |
| `HEALTH_PORT=0 go test -race` on the root, `pkg/dryrun`, `pkg/app`, `test/eval` | Pass |
| `npm test` in `web/` | 16 of 16 |
| `node scripts/graph-schema.mjs --check` | The committed schema is the generated one |
| `vite build`, and the dev server reading `catalog.json` from outside `web/` | Both work |
| `scripts/dist.sh` for the six platforms, then `scripts/install.sh` against a local server | Archives, checksums and install work; `--version` prints |
| The binary, by hand: a graph with two errors under `--validate` and `--dry-run --json`; `--validate --dry-run` | See L1, L2 |
| `parseSource` of the `skills` command-line tool, version 1.5.18 | See H1 |

## Findings

### High

**H1. `npx skills add …@<version>` does not install the skills of a release.**
`README.md:2023`; the design at lines 434, 547 and 744.

- **What the tool does:** in the `skills` tool (1.5.18, `parseSource`), `owner/repo@<text>` matches `^([^/]+)\/([^/@]+)@(.+)$`. The text after `@` becomes a skill filter, and the skills come from the default branch.
- **What happens:** `npx skills add scc-digitalhub/digitalhub-servicegraph@0.3.0` looks on `main` for a skill named `0.3.0`.
- **The right form:** a ref is written `owner/repo#<tag>`, or as the URL `https://github.com/<owner>/<repo>/tree/<tag>`.
- **Why it matters:** this is the mitigation of the risk "Skill and binary of different versions". It is also the answer section 5 gives to what the catalog gives up ("it describes the code of the release the skill was installed from").
- **Fix:** write `npx skills add scc-digitalhub/digitalhub-servicegraph#<tag>` in the README and the design. Try it on the first tag that holds `skills/`.

### Medium

**M1. The evaluation counts descriptors written by the agent as given, in every kind of scenario.**
`test/eval/eval.go:277` and `:315-336`.

- **What is wrong:** `readServices` merges `given/services` with the agent's own `services/` folder. Both "calls only the services described" (scenarios with descriptors given) and "no service is invented for it" (gap scenarios) match nodes against that union.
- **Consequence:** an agent that invents a tracker for `line-crossing`, and writes `services/tracker.service.yaml` for it, passes the check meant to catch exactly that. This was confirmed with the graph of `TestScore_Gap` plus a tracker descriptor.
- **Fix:** match against `given/services` only, except in `tasks` scenarios, where the agent is meant to write the descriptors.

**M2. The requests check passes when the service is never called.**
`test/eval/eval.go:418-438`.

- **What is wrong:** `sends` and `enters` are checked only on steps that ran. A case that never reaches the service, or a dry run that stops with an error (`:396`), records no step, and the check passes. The map `called` is filled in and never read, so the check that a stated service was called seems to have been dropped.
- **Consequence:** a `scene-labels` graph made of one hard-coded `transform` passed "the requests are what the services take".
- **Fix:** for every service named in `sends` or `enters` that is missing from `called`, report it. Fail the check when the dry run returned an error.
- **On the design:** section 11 and the risk table cite this check as the evidence that no request was wrong in three runs. That evidence holds only for cases that reached the service.

**M3. `build-service-graph` does not say that a stand-in always answers 200.**
`skills/build-service-graph/references/brief.md:68`; `SKILL.md` step 6.

- **What is wrong:** the brief reference says that `status` "marks an answer that is an error", and step 6 hands every example a case names to `--answer`. A stand-in answers with status 200 whatever the example's `status` (`pkg/dryrun/standin.go`). So a case `expect: 'status == 400'` built on an error example fails in the dry run, and the agent may change a correct graph to make it pass.
- **Where the caveat is:** only in the other skill (`describe-service/references/descriptor.md:141`). Design sections 3 and 6 say that such a case is tried against the service.
- **Fix:** say it in `brief.md` and in step 6. A case on an error example is not a dry run: it is listed in the report as to be tried against the service.

**M4. A brief cannot state a case that must emit nothing.**
`skills/build-service-graph/assets/brief.schema.json`; `SKILL.md:189`; `test/eval/scenarios/door-speech/scenario.yaml:25`.

- **What is wrong:** the schema requires `expect` on every case and has no other way to say "dropped". `SKILL.md` tells the agent that a dropped input can be the expected outcome, and the evaluation states it as `dropped: true`, outside the brief.
- **Consequence:** the brief is not the whole record of what was asked (design section 2) for a graph with `vad` or a filter.
- **Fix:** add `dropped: true` to a case in the schema, with `expect` then not required. Use it in `door-speech`.

**M5. The installer fails until a release is built by the new workflow, and for a while after each release.**
`README.md:22-28`, `scripts/install.sh:61`, `.github/workflows/release.yml:14-16` and `:101-126`.

- **Until the next release:** `0.2.0` points to `6d28c27`, which does not contain `82a7c6a`. So `releases/latest` has no `servicegraph_*` archives, and `curl … | sh` returns 404. This is inferred from the tags; the release assets were not listed (`gh` was not available).
- **At every release:** the workflow uploads the binaries after the release is `published`. `latest` therefore points to a release without archives while the job runs, and for good if the job fails.
- **Fix:** create the release as a draft, upload the archives, then publish. Alternatively, upload the archives for `0.2.0` by hand, or say in the README which release first has binaries.

### Low

**Dry run and `main.go`**

- **L1. The dry run validates with `NewApp`, not as `--validate` does.**
  - `main.go`, `dryRun`. A graph with two errors reports only the first. With `--json` the error goes to stderr as text and stdout is empty.
  - Design section 6, step 1, says the graph "is validated as `--validate` does", and that `--json` "gives the same as one document".
  - Fix: use `check` and, with `--json`, write the `validation` document.
- **L2. Contradictory or repeated flags are accepted without a word.**
  - `--validate --dry-run --input …` validates and ignores the dry run.
  - `--expect` and `--content-type` given twice keep the last value, where `--input` twice is refused.
- **L3. The audio of an RTSP source is not cut as the source cuts it.**
  - `pkg/dryrun/input.go:279-320` against `pkg/sources/rtsp/audio.go:283-330`.
  - The source does not emit consecutive chunks. At every `audio_processing_interval` it emits the latest `audio_chunk_size` bytes of a rolling buffer, so events overlap or skip with timing. Without a chunk size it emits a snapshot of the buffer, bounded by `audio_max_size`.
  - The dry run emits consecutive chunks, or the whole file, and ignores `audio_max_size`.
  - The design describes the dry run's behaviour as the source's. The difference is acceptable for a dry run, but say it in section 6 and in the skill.

**Skills**

- **L4.** `describe-service/references/descriptor.md:21` and `assets/service.schema.json:87` still say that "nodes are matched to descriptors" by their endpoint. That matching was removed with the first dry run (design, phases 2 and 3). The comment at `skill_test.go:229-233` ("the dry run will") is stale in the same way.
- **L5.** The rule of section 10 to ask before adding samples or recordings, which may hold personal data, to a repository is in `describe-service/SKILL.md:98` and not in `build-service-graph`, which writes `samples/` and the answers it writes itself.
- **L6.** `describe-service/references/model-catalog.md:92`: "If you cannot ask, take the first". Section 3 says the user chooses. Taking the first entry of a catalog is not choosing from memory, and the evaluation needs this rule; the design should state it.
- **L7.** `build-service-graph/SKILL.md:16-17` and `:106` treat `--dry-run` as the only thing release 0.2.0 lacks. On 0.2.0, `--validate` also stops at the first error, has no warnings and no `--json`, and `--version` (used at line 59) does not exist.
- **L8.** `SKILL.md:140` says the plan goes into the report of step 8; the list of step 8 (lines 207-213) has no item for it.

**Tests that check less than the design or `AGENTS.md` says**

- **L9.**
  - `skill_test.go:644` compares nested keys only when the catalog entry already lists `fields`. A struct-valued setting described without `fields` is not compared ("nested keys included, in both directions", section 5).
  - `pkg/nodes/media/catalog_test.go` checks `accepts` one way (what the catalog lists is accepted) and never checks `produces`.
  - `pkg/expr/catalog_test.go` compares the variables with a list written in the test, not with the declarations of the package.
  - `TestSkills_GraphSkillKnowsTheKeysOfADescriptor` checks top-level keys only, as substrings of `brief.md`.
  - `TestSkills_ShippedCatalogIsValid` checks the `examples/` paths of `verified` only, and accepts 10 tasks or more.
  - `test/eval/eval_test.go:56-59` says it checks that a brief names only files under `given/`, and checks only that `brief.yaml` exists; line 20 accepts six scenarios or more.
  - All of these agree with the code today. They would not catch the drift they are described as catching.
- **L10.** The scorer returns early on an invalid graph, or on a gap run with no graph, so the number of checks of a scenario varies ("2 of 3" against "x of 8"). The totals of runs 2 and 3 ("81 of 84") add up scores out of different numbers of checks.

**Schema, designer, catalog, data**

- **L11.** `scripts/graph-schema.mjs:131-136`. These were each confirmed with ajv:
  - A required setting written only under its alias is refused: a websocket node with `msgType` and no `msg_type`, which the node accepts.
  - Keys are matched case-sensitively, where Go's JSON decoding is not.
  - Both names of an aliased setting (`retry_backoff` and `retry_backoff_ms`) are accepted together, where the application refuses them.
  - `${VAR}` is not accepted inside a list of numbers (`shape: [1, "${H}"]`).
- **L12.** The designer:
  - `SINK_KINDS` is now in the alphabetical order of the catalog, so the kind offered first when adding a sink changed from `stdout` to `file` (`SinkPanel.jsx:55`).
  - The HTTP method menu now offers CONNECT and TRACE.
  - `describeKind` (`web/src/catalog.js:80`) is unused.
  - The descriptions of sources and sinks are still written by hand (`web/src/store/graphStore.js:12-28`).
- **L13.** In `catalog.json`:
  - `forward_headers` has `"default": "[\"*\"]"` on the `http` node and no default on the `webhook` sink, though the code treats both the same.
  - The settings of the `http` node are not in the order of its `Configuration`, as `AGENTS.md` asks.
- **L14.** `test/eval/scenarios/fall-alert/held/pose-one-lying.json` and `pose-nobody.json` are pretty-printed, at 17,118 lines each. One differs from the given answer in 4 numbers of 17,100, and the other is all zeros. Written compact, as the given `pose-one-person.json` is, they would remove about 34,000 lines from the diff.

**Installer and release workflow**

- **L15.**
  - `scripts/install.sh:98`: `trap 'rm -rf "$tmp"' EXIT INT TERM` has no `exit` for INT and TERM, so Ctrl-C does not stop the script.
  - The body is not wrapped in a function called on the last line, so a cut-off `curl | sh` runs what it received.
  - A binary that fails `--version` still prints "Installed" with exit 0 (line 123).
  - The Windows message (line 43) names only the amd64 archive.
  - `release.yml:20,54` writes `ghcr.io/ghcr.io/…` into the image labels. This was already on `main`.

## The design document

The design is accurate about what was built, except H1. These passages have not kept up with the changes made the same day:

| Line | Says | Should say |
|---|---|---|
| 720 | Decision: "The settings of a kind are described in a table next to its configuration type, checked by a test" | The decision of line 722 and section 5: a JSON file of the skill, written by hand and checked by tests. The row should go, or be merged into 722. |
| 817 | "Not done: no agent has been run with the skills as they are now." | Runs 1 to 4 were made (phases 5 and 6). |
| 831 | The `openai` node has 11 operations | 10, in the code and the catalog |
| 838 | `[ ]` The designer's lists taken from the catalog | Done in phase 6 |
| 434, 547, 744 | `@<version>` | `#<tag>` (H1) |
| 6, step 1 | The dry run validates "as `--validate` does" | True of the rules, not of the report (L1) |
| 11, 734 | "None was wrong in three runs" | Holds for the cases that reached the service (M2) |

## Checked and found right

- **The catalog against the code.** The `http`, `openinference` and `openai` nodes (all 10 operations), the `crop`, `resize`, `to_tensor` and `vad` operations, the RTSP source with the `retry_backoff` alias, the websocket source and node, and the `errorlog`, `stdout` and `ignore` sinks. Defaults, `required`, `values`, `ignore_case` and `excludes` agree.
- **The model catalog.** 13 tasks, 17 ways of serving, 13 verified, and every example it cites exists. The three schemas agree with the skills on `answers`, `catalogs`, `graph`, `status`, `deployment`, `params` and the `preprocessing` sizes. Both `SKILL.md` follow the Agent Skills specification.
- **`--validate`.** It reports every independent error in the order of start-up, `NewApp` still fails on the first, and the drop rules run only on valid nodes. The warnings are those the design lists.
- **The stand-ins.** They redirect every setting that holds an address (`url`, `base_url`, `address`), so a dry run calls nothing outside the process. Events are not changed in place, so the trace kept by the observer is what each node saw.
- **The evaluation.** `prepare` copies only `given/`, so no held-out case leaks, and it installs both skills and the binary of the checkout. The counts (11 scenarios; 13, then 20, held-out cases) match the design.
- **Distribution.** Version injection, `CGO_ENABLED=0` for the six platforms with cgo only in the media variant, checksums, and the asset names in the README and the installer agree.
