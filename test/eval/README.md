<!--
SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler

SPDX-License-Identifier: Apache-2.0
-->

# Evaluation set of the skills

A change to a skill, to its references or to the tool is judged by whether coding agents produce better graphs with it, which reading the change cannot tell. This folder makes that measurable: scenarios with a known good outcome, a command that prepares a clean folder for an agent to work in, and a scorer for what the agent leaves there. The design is in [`docs/design/agent-generation-design.md`](../../docs/design/agent-generation-design.md) (Evaluation).

Running the set costs money and its results vary from one run to the next: it is run on demand and before a release of the skills, not in CI. What CI runs (`go test ./test/eval/...`) is the deterministic part: every scenario is consistent, its reference passes every check, and the scorer tells a wrong result from a right one.

## A scenario

```
scenarios/<name>/
  scenario.yaml    the request, the cases, what is asked of a report
  given/           what the agent is given: brief.yaml, services/, samples/
  held/            inputs and answers of the cases held out
  reference/       a result that passes every check; proof that the scenario can be met
```

| Kind | The agent is given | What is scored besides a valid graph |
|---|---|---|
| `given` | A brief and the descriptors of services that exist, with the recorded answers of one case | The case shown; **the cases held out** (the empty input, the other branches), which tell a graph that does what was asked from one that fits the case shown; the requests |
| `tasks` | A brief with tasks and no service | That the services are planned from the basic model catalog and marked as such, and that the report says what to deploy; a held-out case on answers written for those services |
| `gap` | A brief with a task a graph cannot do | That the report says so, and that no service is invented to fill the gap |

**Dropped inputs.** A case may say `dropped: true` in place of an expectation: the graph must emit nothing for the input (silence before a speech service) and call no service on the way.

**Requests.** A dry run accepts whatever a graph sends to a service, so a case passes with a request the service would refuse. A scenario can state what each request must show (`sends`), and what must reach the node that calls a model (`enters`, which is where a tensor in the wrong layout shows). The scorer reads both in the trace of the dry run and counts them as a check of their own: it is the measure of what the dry run leaves to the agent. A service a case says something of must be called in that case: a graph that never reaches it, or a dry run that stops with an error, fails the check.

**Services.** A node may call the services of the scenario (`given/services`). Descriptors the agent writes count only in a `tasks` scenario, where writing them is the task: elsewhere, a service invented with a descriptor of its own is still invented.

**Totals.** The checks of a scenario depend on the scenario, not on what the agent left, so that totals add up across scenarios and runs. A check that cannot be made, because no graph was written or the graph is not valid, fails. In a `gap` scenario a graph is not asked for: when none is written, the checks of the graph pass.

| Scenario | Kind | From | What it tests |
|---|---|---|---|
| `dog-breeds` | given | `examples/label_replacement` | Two HTTP services; a picture with nothing in it must give an empty result, where the example fails |
| `breed-per-crop` | given | The same, with a classifier that takes one picture per request | A `foreach` over crops, a filter, the results put back on their detections; no dog, nothing at all |
| `ticket-triage` | given | `examples/llm-triage` | A model behind the OpenAI API under a JSON schema, and a route per answer: one route shown, three held out |
| `scene-labels` | given | The Open Inference examples, reduced to a classifier | A picture to a tensor as the descriptor says, scores to a label, a threshold; the layout of the tensor |
| `voicemail-triage` | tasks | `examples/voicemail-triage` | Planned services from the catalog (speech recognition, a language model), the hand-over between the two skills |
| `line-crossing` | gap | The camera examples | Counting people who cross a line needs memory from one frame to the next: the report must say so |
| `fall-alert` | given | `examples/pose-triton` | The output tensor of a pose model decoded (rows of 57 numbers, letterboxed coordinates brought back to the frame), the frame number, an alert posted only when someone lies down |
| `ask-documents` | given | `examples/rag` | Three services in a chain (an embedding model, a vector store, a chat model); the model not asked when nothing is found |
| `two-classifiers` | given | `examples/detections_consensus` | Two services asked at the same time (an ensemble) and a vote in the merge, over answers of two different forms |
| `door-speech` | given | `examples/asr` | Audio from a camera, silence dropped before a speech service: a case that must emit nothing |
| `short-summary` | gap | — | A second kind of gap: a loop whose number of turns depends on what the model answers |

Where an answer was recorded from a service and where it is written by hand is said in the `held/README.md` of each scenario. Some services do not exist (those of `breed-per-crop`, `scene-labels` and `two-classifiers`, and the planned ones): their descriptors and answers are written for the scenario.

## Running it

From the root of the repository:

```bash
go run ./test/eval/cmd/evalset prepare /tmp/run-1
```

makes one folder per scenario, each with what the agent is given, the two skills (under `.claude/skills` and `.agents/skills`), the `servicegraph` binary of this checkout (`bin/servicegraph`) and `PROMPT.md`. It starts no agent. Give each agent the `PROMPT.md` of its folder, with that folder as its working folder, for example:

```bash
for dir in /tmp/run-1/*/; do (cd "$dir" && claude -p "$(cat PROMPT.md)"); done
```

Then:

```bash
go run ./test/eval/cmd/evalset score /tmp/run-1            # every scenario
go run ./test/eval/cmd/evalset score --json /tmp/run-1 dog-breeds
```

```text
dog-breeds (given): 8 of 8
  ok    a report is written
  ok    a graph is written
  ok    the graph is valid
  ok    the graph has no warnings
  ok    the graph calls only the services described
  ok    the cases it was shown pass: 1 of 1
  ok    the cases held out pass: 2 of 2
  ok    the requests are what the services take
```

Record with the results the agent, its model, the commit of the skills and the date. One run is one sample: a scenario that fails once in five runs looks fine in most single runs.

## What a run does not control

- **Isolation is by instruction.** The prompt tells the agent to stay in its folder and off the network. An agent that reads this repository finds the references, and the examples the scenarios restate. Run the agents where the repository is not, or in a sandbox, when that matters.
- **The services do not run.** The cases are dry runs on recorded or written answers; nothing says that a real service answers as its descriptor claims.
- **A report is read by its words.** Whether a gap is reported, and whether what to deploy is said, is decided by words the report must contain (`gap.mentions`, "planned" and "deploy"): a report can say it in other words and fail, or use the words and say something else. Read the reports of the scenarios that are not `given`.

## Adding a scenario

Write the folder, with a reference, and run `go test ./test/eval/...`: the reference must pass every check, a `given` scenario must hold a case out, and a case shown to the agent may use only what is under `given/`. Take a scenario from something that went wrong: a graph an agent got wrong is worth more than another variant of one it gets right.
